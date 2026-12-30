package pandascore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// Provider implements competition.DataProvider against the PandaScore API.
type Provider struct {
	Budget    RequestBudget
	mapsMu    sync.Mutex
	mapsFetch singleflight.Group
	maps      map[string]mapsCacheEntry
	config    Config
	client    *http.Client
	now       func() time.Time
	log       *slog.Logger
}

func NewProvider(config Config, client *http.Client) *Provider {
	if client == nil {
		client = http.DefaultClient
	}
	return &Provider{config: config, client: client, now: time.Now, log: slog.Default().With("provider", "pandascore")}
}

func (p *Provider) ProviderName() string { return "PANDASCORE" }

// gameSpec is one game's slice of PandaScore's API: its own path prefix and
// (CS2 only) an extra filter — PandaScore's /csgo path still serves the
// pre-rebrand CS:GO game too, so cs-2 narrows it; /dota2 has no such split
// and needs no filter at all (confirmed against PandaScore's own API
// reference: no videogame_title filter exists for Dota 2 endpoints).
type gameSpec struct {
	code       competition.GameCode
	pathPrefix string
	filter     string
}

var supportedGames = []gameSpec{
	{code: competition.GameCS2, pathPrefix: "csgo", filter: "filter[videogame_title]=cs-2"},
	{code: competition.GameDota2, pathPrefix: "dota2"},
}

// endpoint builds this game's URL for path, appending the game filter (when
// it has one) plus any extra query parameters. Every parameter goes through
// here rather than being concatenated at the call site: the first one needs
// "?" and the rest need "&", and getting that wrong silently produced
// /dota2/tournaments/past&sort=-end_at — a path PandaScore answers with 404
// "Route not found", which is exactly how Dota 2's past tournaments went
// unsynced from the day the game was added. CS2 hid the bug, because its
// own filter had already opened the query string.
func (g gameSpec) endpoint(path string, params ...string) string {
	if g.filter != "" {
		params = append([]string{g.filter}, params...)
	}
	for _, param := range params {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + param
	}
	return path
}

// UpcomingEvents refreshes the local event catalog from PandaScore's
// tournament endpoints, once per supported game (see supportedGames). We
// still expose a PandaScore *series* as our domain Event (so one
// subscription covers all child stages), but enrich it with tournament-level
// tier information and the series' full/league name.
//
// This matches PandaScore's current hierarchy (League -> Series -> Tournament
// -> Match) and avoids an N+1 "fetch tournaments for each series" pattern:
// three paginated tournament lists per game are enough for the whole catalog.
func (p *Provider) UpcomingEvents(ctx context.Context) ([]competition.Event, error) {
	var events []competition.Event
	var errs []error
	for _, game := range supportedGames {
		gameEvents, err := p.upcomingEventsForGame(ctx, game)
		events = append(events, gameEvents...)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", game.code, err))
			p.log.Error("upcoming events partially unavailable for game", "game", game.code, "error", err)
		}
	}
	p.log.Info("upcoming events synchronized", "count", len(events), "failedGames", len(errs))
	return events, errors.Join(errs...)
}

//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled
func (p *Provider) upcomingEventsForGame(ctx context.Context, game gameSpec) ([]competition.Event, error) {
	lists := []struct {
		path   string
		status competition.EventStatus
		pages  int
		query  []string
	}{
		{path: "running", status: competition.EventRunning, pages: -1},
		{path: "upcoming", status: competition.EventUpcoming, pages: -1},
		{path: "past", status: competition.EventFinished, pages: 1, query: []string{"sort=-end_at"}},
	}
	batches := make([][]tournamentDTO, 0, len(lists))
	var fetchErr error
	for _, list := range lists {
		dtos, err := fetchPages[tournamentDTO](ctx, p, game.endpoint("/"+game.pathPrefix+"/tournaments/"+list.path, list.query...), list.pages)
		batches = append(batches, dtos)
		if err != nil {
			fetchErr = fmt.Errorf("%s tournaments: %w", list.path, err)
			// A missing higher-priority list makes lower-priority statuses ambiguous.
			break
		}
	}

	bySeries := map[int64]competition.Event{}
	now := p.now()
	add := func(dto tournamentDTO, status competition.EventStatus) {
		serie := dto.Serie
		if serie.ID == 0 {
			serie.ID = dto.SerieID
		}
		if serie.ID == 0 {
			return
		}
		if serie.League.ID == 0 && serie.League.Name == "" {
			serie.League = dto.League
		}
		e := mapEvent(serie, game.code, now)
		e.Status = status
		if e.StartsAt == nil {
			e.StartsAt = dto.BeginAt
		}
		if e.EndsAt == nil {
			e.EndsAt = dto.EndAt
		}
		e.Tier = betterTier(e.Tier, mapTier(dto.Tier))

		merged, ok := bySeries[serie.ID]
		if !ok {
			bySeries[serie.ID] = e
			return
		}
		if len(e.Name) > len(merged.Name) {
			merged.Name = e.Name
		}
		merged.StartsAt = earlierTime(merged.StartsAt, e.StartsAt)
		merged.EndsAt = laterTime(merged.EndsAt, e.EndsAt)
		merged.Tier = betterTier(merged.Tier, e.Tier)
		merged.Status = status
		bySeries[serie.ID] = merged
	}

	for i := len(batches) - 1; i >= 0; i-- {
		for _, dto := range batches[i] {
			add(dto, lists[i].status)
		}
	}

	events := make([]competition.Event, 0, len(bySeries))
	for _, e := range bySeries {
		events = append(events, e)
	}
	return events, fetchErr
}

// specFor looks up a GameCode's gameSpec — the events passed to Matches
// come back from UpcomingEvents, so a code that isn't in supportedGames
// would mean a caller round-tripped an Event this provider never produced.
func specFor(code competition.GameCode) (gameSpec, bool) {
	for _, g := range supportedGames {
		if g.code == code {
			return g, true
		}
	}
	return gameSpec{}, false
}

// gameBatch pairs a game's endpoint spec with one batch of that game's own
// events — events must never mix across games in a single filter[serie_id]
// request, since the path prefix and filter differ per game.
type gameBatch struct {
	game  gameSpec
	batch []competition.Event
}

// Matches fetches independent event batches and returns completed batches even if one fails.
func (p *Provider) Matches(ctx context.Context, events []competition.Event) ([]competition.Match, error) {
	return p.matches(ctx, events, false)
}

// FullMatches also covers withdrawals with no begin_at on cold sweeps.
func (p *Provider) FullMatches(ctx context.Context, events []competition.Event) ([]competition.Match, error) {
	return p.matches(ctx, events, true)
}

func (p *Provider) matches(ctx context.Context, events []competition.Event, full bool) ([]competition.Match, error) {
	batchSize := p.config.EventBatchSize
	if batchSize < 1 {
		batchSize = 1
	}
	concurrency := p.config.MaxConcurrency
	if concurrency < 1 {
		concurrency = 1
	}

	byGame := map[competition.GameCode][]competition.Event{}
	var order []competition.GameCode
	for _, e := range events {
		if _, seen := byGame[e.Game]; !seen {
			order = append(order, e.Game)
		}
		byGame[e.Game] = append(byGame[e.Game], e)
	}

	var batches []gameBatch
	for _, code := range order {
		game, ok := specFor(code)
		if !ok {
			p.log.Error("skipping matches for an unsupported game code", "game", code)
			continue
		}
		group := byGame[code]
		for start := 0; start < len(group); start += batchSize {
			end := start + batchSize
			if end > len(group) {
				end = len(group)
			}
			batches = append(batches, gameBatch{game: game, batch: group[start:end]})
		}
	}

	results := make([]matchBatchResult, len(batches))
	var g errgroup.Group
	g.SetLimit(concurrency)
	for i, gb := range batches {
		g.Go(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			ids := make([]string, 0, len(gb.batch))
			for _, e := range gb.batch {
				ids = append(ids, e.ExternalID)
			}
			path := p.matchesPath(gb.game, ids)
			dtos, err := p.fetchMatchBatch(ctx, path, full)
			batchMatches := make([]competition.Match, 0, len(dtos))
			for _, dto := range dtos {
				mapped := mapMatch(dto, gb.game.code)
				mapped.Maps = p.optionalMapScores(ctx, mapped, gb.game.code)
				batchMatches = append(batchMatches, mapped)
			}
			results[i] = matchBatchResult{matches: batchMatches, complete: err == nil}
			if err != nil {
				return fmt.Errorf("%s matches batch %d: %w", gb.game.code, i+1, err)
			}
			return nil
		})
	}
	matches, err := mergeMatchBatches(batches, results, g.Wait())
	p.log.Info("matches fetched", "events", len(events), "matches", len(matches), "partial", err != nil)
	return matches, err
}

type matchBatchResult struct {
	matches  []competition.Match
	complete bool
}

func (p *Provider) fetchMatchBatch(ctx context.Context, path string, full bool) ([]matchDTO, error) {
	matches, err := fetchPages[matchDTO](ctx, p, path, -1)
	if err != nil || !full || !strings.Contains(path, "range[begin_at]=") {
		return matches, err
	}
	path = strings.Replace(path, "range[begin_at]=", "range[scheduled_at]=", 1) + "&filter[status]=canceled,postponed"
	extra, err := fetchPages[matchDTO](ctx, p, path, -1)
	seen := make(map[int64]bool, len(matches))
	for _, m := range matches {
		seen[m.ID] = true
	}
	for _, m := range extra {
		if !seen[m.ID] && (m.Status == "canceled" || m.Status == "postponed") {
			matches = append(matches, m)
			seen[m.ID] = true
		}
	}
	return matches, err
}

func mergeMatchBatches(batches []gameBatch, results []matchBatchResult, err error) ([]competition.Match, error) {
	var matches []competition.Match
	var failed []common.EventID
	completed := 0
	for i, batch := range results {
		matches = append(matches, batch.matches...)
		if !batch.complete {
			for _, event := range batches[i].batch {
				failed = append(failed, event.ID)
			}
			continue
		}
		completed++
	}
	if err != nil && (completed > 0 || len(matches) > 0) {
		err = &competition.PartialMatchFetchError{FailedEventIDs: failed, Cause: err}
	}
	return matches, err
}

// matchesPath combines the series filter with an optional begin_at window, avoiding
// repeated reads of finished history. Leave the window empty if either bound is unset.
func (p *Provider) matchesPath(game gameSpec, serieIDs []string) string {
	params := []string{"filter[serie_id]=" + strings.Join(serieIDs, ",")}
	if window := p.matchWindow(); window != "" {
		params = append(params, window)
	}
	return game.endpoint("/"+game.pathPrefix+"/matches", params...)
}

func (p *Provider) matchWindow() string {
	if p.config.MatchWindowPast <= 0 || p.config.MatchWindowFuture <= 0 {
		return ""
	}
	now := p.now()
	return "range[begin_at]=" + now.Add(-p.config.MatchWindowPast).UTC().Format(time.RFC3339) +
		"," + now.Add(p.config.MatchWindowFuture).UTC().Format(time.RFC3339)
}

// fetchPages returns completed pages alongside a request or decoding error.
//
//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled; tracked for a future dedicated refactor rather than fixed as a side effect of adding this linter
func fetchPages[T any](ctx context.Context, p *Provider, path string, maxPages int) ([]T, error) {
	if strings.TrimSpace(p.config.Token) == "" {
		return nil, fmt.Errorf("pandascore token is not configured")
	}

	var result []T
	page := 1
	var total *int
	for maxPages <= 0 || page <= maxPages {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		pageURL := fmt.Sprintf("%s%s%sper_page=%d&page=%d", p.config.BaseURL, path, sep, p.config.PageSize, page)
		p.log.Debug("requesting pandascore resource", "path", strings.SplitN(path, "?", 2)[0], "page", page)

		body, headers, err := p.get(ctx, pageURL, false)
		if err != nil {
			return result, fmt.Errorf("pandascore page %d: %w", page, err)
		}
		if len(body) == 0 {
			body = []byte("[]")
		}

		var batch []T
		if err := json.Unmarshal(body, &batch); err != nil {
			return result, fmt.Errorf("decode pandascore page %d: %w", page, err)
		}
		result = append(result, batch...)

		if totalHeader := headers.Get("X-Total"); totalHeader != "" {
			if v, err := strconv.Atoi(totalHeader); err == nil {
				total = &v
			}
		}

		page++
		if len(batch) != p.config.PageSize {
			break
		}
		if total != nil && len(result) >= *total {
			break
		}
	}
	return result, nil
}

// Rosters reads players embedded in each team response, batching team requests rather
// than fetching each player.
//
// A missing team stays absent from the result. Unknown rosters mustn't replace a stored
// roster with an empty one.
func (p *Provider) Rosters(ctx context.Context, game competition.GameCode, externalTeamIDs []string) ([]competition.ProviderRoster, error) {
	spec, ok := specFor(game)
	if !ok {
		return nil, fmt.Errorf("pandascore: unsupported game %q", game)
	}
	ids := dedupeNonEmpty(externalTeamIDs)
	if len(ids) == 0 {
		return nil, nil
	}
	batchSize := p.config.EventBatchSize
	if batchSize < 1 {
		batchSize = 1
	}
	concurrency := p.config.MaxConcurrency
	if concurrency < 1 {
		concurrency = 1
	}

	var batches [][]string
	for start := 0; start < len(ids); start += batchSize {
		batches = append(batches, ids[start:min(start+batchSize, len(ids))])
	}

	results := make([][]competition.ProviderRoster, len(batches))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(concurrency)
	for i, batch := range batches {
		g.Go(func() error {
			// Deliberately not spec.endpoint: that prepends the game's
			// videogame_title filter, which /{game}/teams rejects outright
			// ("Provided attributes do not exist for this resource", HTTP
			// 400) — so every Counter-Strike roster request failed while
			// Dota 2, which has no such filter, worked. The path prefix
			// already scopes the request to one game; the filter exists to
			// separate CS:GO from CS2 among matches and tournaments, and a
			// team belongs to neither era in particular.
			path := "/" + spec.pathPrefix + "/teams?filter[id]=" + strings.Join(batch, ",")
			dtos, err := fetchPages[teamRosterDTO](ctx, p, path, -1)
			if err != nil {
				return err
			}
			rosters := make([]competition.ProviderRoster, 0, len(dtos))
			for _, dto := range dtos {
				rosters = append(rosters, mapRoster(dto))
			}
			results[i] = rosters
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	var out []competition.ProviderRoster
	for _, batchRosters := range results {
		out = append(out, batchRosters...)
	}
	p.log.Info("rosters synchronized", "game", game, "teams", len(ids), "answered", len(out))
	return out, nil
}

// dedupeNonEmpty keeps the caller's order while dropping blanks and repeats —
// the same team can turn up in several matches of the same batch.
func dedupeNonEmpty(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
