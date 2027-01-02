package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// CompetitionRepository implements competition.Catalog against
// tournament_event, event_stage, team, esport_match, and match_team.
// Providers/stages are auto-created on demand, and event_stage's id is a
// deterministic MD5 UUID
// (NameUUID("stage:<eventID>:<stageExternalID-or-name>")).
type CompetitionRepository struct {
	pool *pgxpool.Pool
}

func NewCompetitionRepository(pool *pgxpool.Pool) *CompetitionRepository {
	return &CompetitionRepository{pool: pool}
}

// gameID resolves a GameCode to game.id. Unlike providerID it never
// auto-inserts: game rows are seeded by migration (see 0001, 0032), so an
// unresolvable code means a GameCode the schema doesn't know about yet —
// a real bug, not a first-sight-of-a-new-provider situation.
func (r *CompetitionRepository) gameID(ctx context.Context, code competition.GameCode) (int16, error) {
	var id int16
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT id FROM game WHERE code = $1`, string(code)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("game code %q is not seeded in the game table", code)
	}
	return id, err
}

// gameCodes batch-resolves game ids to their codes in one round trip, for
// scanEvents — see providerCodes's doc comment for why batching matters here.
func (r *CompetitionRepository) gameCodes(ctx context.Context, ids []int16) (map[int16]competition.GameCode, error) {
	out := map[int16]competition.GameCode{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT id, code FROM game WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int16
		var code string
		if err := rows.Scan(&id, &code); err != nil {
			return nil, err
		}
		out[id] = competition.GameCode(code)
	}
	return out, rows.Err()
}

func (r *CompetitionRepository) providerID(ctx context.Context, code string) (int16, error) {
	code = upper(code)
	var id int16
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT id FROM data_provider WHERE code = $1`, code).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = executor(ctx, r.pool).QueryRow(ctx,
			`INSERT INTO data_provider(code, display_name) VALUES ($1, $1) RETURNING id`, code).Scan(&id)
	}
	return id, err
}

func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

func (r *CompetitionRepository) providerCode(ctx context.Context, id int16) (string, error) {
	var code string
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT code FROM data_provider WHERE id = $1`, id).Scan(&code)
	return code, err
}

const eventSelect = `SELECT id, game_id, provider_id, external_id, name, status, starts_at, ends_at, tier FROM tournament_event`

// escapeLikePattern escapes the three characters that are special inside a
// SQL LIKE/ILIKE pattern (the wildcards '%' and '_', plus the escape
// character itself) so a search term is matched instead of as a
// pattern — pairs with the "ESCAPE '\'" clause in SearchEvents.
func escapeLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func (r *CompetitionRepository) SearchEvents(ctx context.Context, query string, limit int, topTierOnly bool, games []competition.GameCode) ([]competition.Event, error) {
	return r.searchEvents(ctx, query, limit, topTierOnly, games, nil, 0)
}
func (r *CompetitionRepository) AvailableEventPage(ctx context.Context, id common.ChatID, query string, offset, limit int, top bool, games []competition.GameCode) ([]competition.Event, error) {
	return r.searchEvents(ctx, query, limit, top, games, &id, offset)
}
func (r *CompetitionRepository) searchEvents(ctx context.Context, query string, limit int, topTierOnly bool, games []competition.GameCode, excludedChat *common.ChatID, offset int) ([]competition.Event, error) {
	if limit < 1 {
		limit = 1
	} else if limit > 1000 {
		limit = 1000
	}
	if len(games) == 0 {
		// A chat with no games enabled sees nothing — not an error, just
		// an empty result, same as "no events matched the search".
		return nil, nil
	}
	codes := make([]string, len(games))
	for i, g := range games {
		codes[i] = string(g)
	}
	// Event discovery is served entirely from the Postgres catalog: no
	// provider call happens while a user is browsing. ILIKE makes the search
	// explicitly case-insensitive, while the status/end-date predicates keep
	// finished or stale events out of the subscription picker.
	sql := eventSelect + `
		 WHERE name ILIKE ('%' || $1 || '%') ESCAPE '\'
		   AND status IN ('UPCOMING', 'RUNNING')
		   AND (ends_at IS NULL OR ends_at > now())
		   AND game_id IN (SELECT id FROM game WHERE code = ANY($3))`
	if topTierOnly {
		sql += ` AND tier IN ('s', 'a')`
	}
	args := []any{escapeLikePattern(query), limit, codes}
	if excludedChat != nil {
		sql += ` AND NOT EXISTS(SELECT 1 FROM event_subscription s WHERE s.event_id=tournament_event.id AND s.chat_id=$4 AND s.active)`
		args = append(args, excludedChat.Value)
	}
	sql += ` ORDER BY CASE status WHEN 'RUNNING' THEN 0 ELSE 1 END, starts_at ASC NULLS LAST, name ASC, id ASC LIMIT $2`
	if offset > 0 {
		args = append(args, offset)
		sql += fmt.Sprintf(" OFFSET $%d", len(args))
	}
	rows, err := executor(ctx, r.pool).Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return r.scanEvents(ctx, rows)
}

// scanEvents reads every row first (deferring the provider lookup) and then
// resolves all distinct provider ids in one batched query — not one
// providerCode call per row, which would be an N+1 query against
// data_provider on every multi-row event read (SearchEvents, FindEvents).
func (r *CompetitionRepository) scanEvents(ctx context.Context, rows pgx.Rows) ([]competition.Event, error) {
	var out []competition.Event
	var providerIDs, gameIDs []int16
	for rows.Next() {
		e, gameID, providerID, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
		gameIDs = append(gameIDs, gameID)
		providerIDs = append(providerIDs, providerID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	codes, err := r.providerCodes(ctx, providerIDs)
	if err != nil {
		return nil, err
	}
	games, err := r.gameCodes(ctx, gameIDs)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Provider = codes[providerIDs[i]]
		out[i].Game = games[gameIDs[i]]
	}
	return out, nil
}

// providerCodes batch-resolves data_provider ids to their codes in one
// round trip, for scanEvents (see its doc comment).
func (r *CompetitionRepository) providerCodes(ctx context.Context, ids []int16) (map[int16]string, error) {
	out := map[int16]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT id, code FROM data_provider WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int16
		var code string
		if err := rows.Scan(&id, &code); err != nil {
			return nil, err
		}
		out[id] = code
	}
	return out, rows.Err()
}

func scanEvent(row interface {
	Scan(dest ...any) error
}) (competition.Event, int16, int16, error) {
	var e competition.Event
	var gameID, providerID int16
	var tier *string
	if err := row.Scan(&e.ID.Value, &gameID, &providerID, &e.ExternalID, &e.Name, &e.Status, &e.StartsAt, &e.EndsAt, &tier); err != nil {
		return competition.Event{}, 0, 0, err
	}
	if tier != nil {
		e.Tier = competition.EventTier(*tier)
	}
	return e, gameID, providerID, nil
}

func (r *CompetitionRepository) FindEvent(ctx context.Context, id common.EventID) (*competition.Event, error) {
	row := executor(ctx, r.pool).QueryRow(ctx, eventSelect+` WHERE id = $1`, id.Value)
	e, gameID, providerID, err := scanEvent(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	code, err := r.providerCode(ctx, providerID)
	if err != nil {
		return nil, err
	}
	e.Provider = code
	games, err := r.gameCodes(ctx, []int16{gameID})
	if err != nil {
		return nil, err
	}
	e.Game = games[gameID]
	return &e, nil
}

// TeamsForGame implements httpapi.TeamCatalog: one game's teams, most
// recently seen in a match first.
//
// Recency rather than name order, because the Mini App shows a capped list
// and the teams somebody is following right now are the ones worth the
// space. A team that has never appeared in a match still sorts in, just
// last — it is in the catalogue for a reason.
func (r *CompetitionRepository) TeamsForGame(ctx context.Context, game competition.GameCode, limit int) ([]competition.Team, error) {
	return r.teamsForGame(ctx, game, limit, nil)
}

func (r *CompetitionRepository) NamedTeamsForGame(ctx context.Context, game competition.GameCode, names []string) ([]competition.Team, error) {
	return r.teamsForGame(ctx, game, min(len(names), 100), names)
}

func (r *CompetitionRepository) teamsForGame(ctx context.Context, game competition.GameCode, limit int, names []string) ([]competition.Team, error) {
	if limit <= 0 {
		return nil, nil
	}

	selectTeams := `SELECT `
	if len(names) > 0 {
		selectTeams += `DISTINCT ON (lower(t.name)) `
	}
	query := selectTeams + `
		t.id, t.name, t.external_id, COALESCE(t.location, ''),
		COALESCE(t.logo_url, ''), COALESCE(t.hltv_logo_url, ''), COALESCE(t.hltv_location, '')
		FROM team t
		JOIN game g ON g.id = t.game_id
		LEFT JOIN LATERAL (
			SELECT MAX(COALESCE(m.actual_started_at, m.scheduled_at)) AS last_seen
			FROM match_team mt
			JOIN esport_match m ON m.id = mt.match_id
			WHERE mt.team_id = t.id
		) seen ON true
		WHERE g.code = $1`
	args := []any{string(game), limit}
	if len(names) > 0 {
		query += ` AND lower(t.name)=ANY($3::text[])
			ORDER BY lower(t.name), seen.last_seen DESC NULLS LAST, t.name, t.id`
		args = append(args, names)
	} else {
		query += ` ORDER BY seen.last_seen DESC NULLS LAST, t.name, t.id`
	}
	rows, err := executor(ctx, r.pool).Query(ctx, query+` LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []competition.Team
	for rows.Next() {
		var t competition.Team
		if err := rows.Scan(&t.ID.Value, &t.Name, &t.ExternalID, &t.Location, &t.LogoURL, &t.HLTVLogoURL, &t.HLTVLocation); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SearchTeams implements competition.Catalog.SearchTeams: an ILIKE search
// over team names, the same case-insensitive-substring shape SearchEvents
// uses, restricted to the requested games.
func (r *CompetitionRepository) SearchTeams(ctx context.Context, query string, limit int, games []competition.GameCode) ([]competition.Team, error) {
	if limit < 1 {
		limit = 1
	} else if limit > 1000 {
		limit = 1000
	}
	if len(games) == 0 {
		return nil, nil
	}
	codes := make([]string, len(games))
	for i, g := range games {
		codes[i] = string(g)
	}
	// Matched on the folded key, not the stored spelling: "спирит" has to
	// find "Team Spirit" and "ропз" has to find "r0pz". The name is still
	// tested too, so a row whose key hasn't been backfilled yet (see
	// migration 0059) is no worse off than it was before.
	folded := competition.FoldForSearch(query)
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT t.id, t.name, t.external_id, COALESCE(t.location, ''),
		       COALESCE(t.logo_url, ''), COALESCE(t.hltv_logo_url, ''), COALESCE(t.hltv_location, '')
		  FROM team t
		  JOIN game g ON g.id = t.game_id
		 WHERE (t.search_key LIKE ('%' || $1 || '%') ESCAPE '\'
		        OR t.name ILIKE ('%' || $4 || '%') ESCAPE '\')
		   AND g.code = ANY($3)
		 ORDER BY length(t.name), t.name ASC
		 LIMIT $2`, escapeLikePattern(folded), searchFetchLimit(limit), codes, escapeLikePattern(query))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []competition.Team
	for rows.Next() {
		var t competition.Team
		if err := rows.Scan(&t.ID.Value, &t.Name, &t.ExternalID, &t.Location, &t.LogoURL, &t.HLTVLogoURL, &t.HLTVLocation); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rankSearchResults(out, folded, func(t competition.Team) string { return t.Name })
	return trimTo(out, limit), nil
}

// searchFetchLimit reads a few more rows than are shown, so ranking has
// something to choose between: the database orders by length and the ranking
// below reorders by how closely each name answers the query, and a fetch
// capped at exactly the display limit would have already discarded the best
// answer before ranking ever saw it.
func searchFetchLimit(limit int) int {
	return min(limit*5, 200)
}

// rankSearchResults puts the closest answers first — exact, then prefix,
// then merely containing — keeping the database's length order inside each
// band. Stable so equally-ranked names stay in the order they came in.
func rankSearchResults[T any](rows []T, foldedQuery string, name func(T) string) {
	if foldedQuery == "" {
		return
	}
	sort.SliceStable(rows, func(a, b int) bool {
		return competition.SearchRank(name(rows[a]), foldedQuery) < competition.SearchRank(name(rows[b]), foldedQuery)
	})
}

func trimTo[T any](rows []T, limit int) []T {
	if len(rows) > limit {
		return rows[:limit]
	}
	return rows
}

// FillTeamAppearance writes the provider's crest and country for a team, but
// only into columns that are still empty.
//
// The roster sync brings these from the provider's full team object, which
// carries a crest in plenty of cases where the opponent object nested inside
// a match doesn't — 71 of the 100 teams most recently in play had a country
// stored and no picture at all. COALESCE rather than assignment because this
// is filling a gap, not taking over the column: a crest already stored (from
// a match payload that did have one) is the one chats have been seeing.
func (r *CompetitionRepository) FillTeamAppearance(ctx context.Context, teamID common.TeamID, logoURL, location string) error {
	if logoURL == "" && location == "" {
		return nil
	}
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE team
		    SET logo_url = COALESCE(NULLIF(logo_url,''), NULLIF($2, '')),
		        location = COALESCE(NULLIF(location,''), NULLIF($3, '')),
		        updated_at = now()
		  WHERE id = $1
		    AND (COALESCE(logo_url,'')='' AND NULLIF($2, '') IS NOT NULL
		      OR COALESCE(location,'')='' AND NULLIF($3, '') IS NOT NULL)`,
		teamID.Value, logoURL, location)
	return err
}

// FindTeam resolves one team by id — the read a callback carrying only an id
// needs, in place of paging SearchTeams("") per game and hoping the team was
// on one of the pages.
func (r *CompetitionRepository) FindTeam(ctx context.Context, id common.TeamID) (*competition.Team, error) {
	var t competition.Team
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT t.id, t.name, t.external_id, COALESCE(t.location, ''),
		       COALESCE(t.logo_url, ''), COALESCE(t.hltv_logo_url, ''), COALESCE(t.hltv_location, '')
		  FROM team t WHERE t.id = $1`, id.Value).
		Scan(&t.ID.Value, &t.Name, &t.ExternalID, &t.Location, &t.LogoURL, &t.HLTVLogoURL, &t.HLTVLocation)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// FindEvents batch-fetches events by id in one round trip (see the Catalog
// doc comment for why: avoids an N+1 query pattern in list renderers).
func (r *CompetitionRepository) FindEvents(ctx context.Context, ids []common.EventID) ([]competition.Event, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	values := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, eventSelect+` WHERE id = ANY($1)`, values)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return r.scanEvents(ctx, rows)
}

func (r *CompetitionRepository) SaveEvent(ctx context.Context, e competition.Event) (competition.Event, error) {
	providerID, err := r.providerID(ctx, e.Provider)
	if err != nil {
		return competition.Event{}, err
	}
	gameID, err := r.gameID(ctx, e.Game)
	if err != nil {
		return competition.Event{}, err
	}
	var tier *string
	if e.Tier != competition.TierUnknown {
		t := string(e.Tier)
		tier = &t
	}
	_, err = executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO tournament_event(id, game_id, provider_id, external_id, name, status, starts_at, ends_at, tier, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now(), now())
		 ON CONFLICT (id) DO UPDATE SET provider_id = excluded.provider_id, external_id = excluded.external_id,
		   name = excluded.name, status = excluded.status, starts_at = excluded.starts_at, ends_at = excluded.ends_at,
		   tier = excluded.tier, updated_at = now()`,
		e.ID.Value, gameID, providerID, e.ExternalID, e.Name, e.Status, e.StartsAt, e.EndsAt, tier)
	return e, err
}

// matchSelect fetches everything a domain Match needs — the match row, its
// stage (if any), and both participant teams — in a single round trip via
// LEFT JOINs, so listing N matches costs one query rather than N.
// teamFrom assembles one side of a match from the nullable columns the
// LEFT JOINs produce. Nil id means the side isn't decided yet — a real
// state on a bracket that hasn't been drawn, not a missing row.
func teamFrom(id *[16]byte, name, externalID, location, logo, hltvLogo, hltvLocation *string) *competition.Team {
	if id == nil {
		return nil
	}
	team := &competition.Team{ID: common.TeamID{Value: *id}}
	for target, value := range map[*string]*string{
		&team.Name: name, &team.ExternalID: externalID, &team.Location: location,
		&team.LogoURL: logo, &team.HLTVLogoURL: hltvLogo, &team.HLTVLocation: hltvLocation,
	} {
		if value != nil {
			*target = *value
		}
	}
	return team
}

const matchSelect = `
	SELECT m.id, m.event_id, m.external_id, m.status, m.series_kind, m.series_size,
	       m.scheduled_at, m.actual_started_at, m.finished_at, m.first_score, m.second_score, m.poll_schedule_observed_at,
 (SELECT jsonb_agg(jsonb_build_object('position',s.position,'name',s.name,'first',s.first_score,'second',s.second_score) ORDER BY s.position) FROM match_map_score s JOIN tournament_event map_event ON map_event.id=m.event_id JOIN game map_game ON map_game.id=map_event.game_id AND map_game.code='CS2' WHERE s.match_id=m.id),
	       -- Stored as rows (match_stream); assembled back into one value
	       -- here so listing N matches still costs one round trip. The
	       -- shape on the wire is a transport detail — what matters is that
	       -- a broadcast is a row you can index, join and count.
	       (SELECT jsonb_agg(jsonb_build_object('url', ms.url, 'language', ms.language,
	                                            'main', ms.main, 'official', ms.official)
	                         ORDER BY ms.official DESC, ms.main DESC, ms.url)
	          FROM match_stream ms WHERE ms.match_id = m.id) AS streams,
	       es.name, es.external_id,m.playoff_round,m.playoff_slot,
	       t1.id, t1.name, t1.external_id, t1.location, t1.logo_url, t1.hltv_logo_url, t1.hltv_location,
	       t2.id, t2.name, t2.external_id, t2.location, t2.logo_url, t2.hltv_logo_url, t2.hltv_location
	  FROM esport_match m
	  LEFT JOIN event_stage es ON es.id = m.stage_id
	  LEFT JOIN match_team mt1 ON mt1.match_id = m.id AND mt1.position = 1
	  LEFT JOIN team t1 ON t1.id = mt1.team_id
	  LEFT JOIN match_team mt2 ON mt2.match_id = m.id AND mt2.position = 2
	  LEFT JOIN team t2 ON t2.id = mt2.team_id`

func scanMatch(row interface {
	Scan(dest ...any) error
}) (*competition.Match, error) {
	var m competition.Match
	var firstScore, secondScore *int
	var streamsRaw, mapsRaw []byte
	var stageName, stageExternalID *string
	var t1ID, t2ID *[16]byte
	var t1Name, t1ExternalID, t1Location, t1Logo, t1HLTVLogo, t1HLTVLocation *string
	var t2Name, t2ExternalID, t2Location, t2Logo, t2HLTVLogo, t2HLTVLocation *string

	if err := row.Scan(&m.ID.Value, &m.EventID.Value, &m.ExternalID, &m.Status, &m.Format.Kind, &m.Format.Size,
		&m.ScheduledAt, &m.ActualStartedAt, &m.FinishedAt, &firstScore, &secondScore, &m.PollScheduleObservedAt, &mapsRaw, &streamsRaw,
		&stageName, &stageExternalID, &m.Round.Code, &m.Round.Slot,
		&t1ID, &t1Name, &t1ExternalID, &t1Location, &t1Logo, &t1HLTVLogo, &t1HLTVLocation,
		&t2ID, &t2Name, &t2ExternalID, &t2Location, &t2Logo, &t2HLTVLogo, &t2HLTVLocation); err != nil {
		return nil, err
	}
	if len(mapsRaw) > 0 {
		if err := json.Unmarshal(mapsRaw, &m.Maps); err != nil {
			return nil, err
		}
	}
	if firstScore != nil && secondScore != nil {
		m.Score = &competition.MatchScore{First: *firstScore, Second: *secondScore}
	}
	if len(streamsRaw) > 0 {
		if err := json.Unmarshal(streamsRaw, &m.Streams); err != nil {
			return nil, fmt.Errorf("decode match streams: %w", err)
		}
	}
	if stageName != nil {
		m.Stage = stageName
		m.StageExternalID = stageExternalID
	}
	m.FirstTeam = teamFrom(t1ID, t1Name, t1ExternalID, t1Location, t1Logo, t1HLTVLogo, t1HLTVLocation)
	m.SecondTeam = teamFrom(t2ID, t2Name, t2ExternalID, t2Location, t2Logo, t2HLTVLogo, t2HLTVLocation)
	return &m, nil
}

func (r *CompetitionRepository) FindMatch(ctx context.Context, id common.MatchID) (*competition.Match, error) {
	row := executor(ctx, r.pool).QueryRow(ctx, matchSelect+` WHERE m.id = $1`, id.Value)
	m, err := scanMatch(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

func (r *CompetitionRepository) findMatches(ctx context.Context, query string, args ...any) ([]competition.Match, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, matchSelect+query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]competition.Match, 0)
	for rows.Next() {
		m, err := scanMatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func (r *CompetitionRepository) FindMatchesByIDs(ctx context.Context, ids []common.MatchID) ([]competition.Match, error) {
	values := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		values[i] = id.Value
	}
	return r.findMatches(ctx, ` WHERE m.id = ANY($1)`, values)
}

func (r *CompetitionRepository) FindUnstartedMatches(ctx context.Context, eventID common.EventID) ([]competition.Match, error) {
	return r.findMatches(ctx, ` WHERE m.event_id = $1 AND m.status = $2`, eventID.Value, competition.MatchNotStarted)
}

// FindUnstartedMatchesForEvents batch-fetches not-started matches across
// several events in one round trip (see the Catalog doc comment for why).
func (r *CompetitionRepository) FindUnstartedMatchesForEvents(ctx context.Context, eventIDs []common.EventID) ([]competition.Match, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	values := make([]uuid.UUID, len(eventIDs))
	for i, id := range eventIDs {
		values[i] = id.Value
	}
	return r.findMatches(ctx, ` WHERE m.event_id = ANY($1) AND m.status = $2`, values, competition.MatchNotStarted)
}

// FindPlayableMatchesForEvents adds the matches in play to the ones still
// to come — see the port's doc comment.
func (r *CompetitionRepository) FindPlayableMatchesForEvents(ctx context.Context, eventIDs []common.EventID) ([]competition.Match, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	values := make([]uuid.UUID, len(eventIDs))
	for i, id := range eventIDs {
		values[i] = id.Value
	}
	return r.findMatches(ctx, ` WHERE m.event_id = ANY($1)
	  AND (m.status IN ('NOT_STARTED','RUNNING') OR
	       (m.status='POSTPONED' AND m.scheduled_at > now() AND m.actual_started_at IS NULL))`, values)
}

func (r *CompetitionRepository) SetMatchSnapshotIncomplete(ctx context.Context, ids []common.EventID, incomplete bool) error {
	if len(ids) == 0 {
		return nil
	}
	values := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		values[i] = id.Value
	}
	_, err := executor(ctx, r.pool).Exec(ctx, `
		UPDATE tournament_event SET match_snapshot_incomplete=$2
		WHERE id=ANY($1) AND match_snapshot_incomplete<>$2`, values, incomplete)
	return err
}

func (r *CompetitionRepository) MatchSnapshotReady(ctx context.Context, id common.EventID) (bool, error) {
	var ready bool
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM tournament_event e
			WHERE e.id=$1 AND NOT e.match_snapshot_incomplete
			  AND EXISTS (SELECT 1 FROM esport_match m WHERE m.event_id=e.id)
			  AND NOT EXISTS (
			    SELECT 1 FROM esport_match m
			    WHERE m.event_id=e.id AND m.status NOT IN ('FINISHED','CANCELLED','FORFEIT')
			  )
		)`, id.Value).Scan(&ready)
	return ready, err
}

// MatchSyncActivity reports live and near-term activity for events with relevant matches.
func (r *CompetitionRepository) MatchSyncActivity(ctx context.Context, eventIDs []common.EventID, hotBefore time.Time) (map[common.EventID]bool, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	values := make([]uuid.UUID, len(eventIDs))
	for i, id := range eventIDs {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT event_id, bool_or(hot)
		FROM (
			SELECT m.event_id, (e.status<>'FINISHED' OR
              COALESCE(m.actual_started_at,m.scheduled_at,e.ends_at,m.updated_at) >= now()-interval '24 hours')
              AND (m.status='RUNNING' OR m.scheduled_at IS NULL OR m.scheduled_at <= $2) AS hot
			FROM esport_match m JOIN tournament_event e ON e.id=m.event_id WHERE m.event_id=ANY($1)
			  AND (m.status IN ('RUNNING','NOT_STARTED') OR (m.status='POSTPONED' AND m.scheduled_at IS NOT NULL))
			UNION ALL
			SELECT m.event_id, true FROM esport_match m
			WHERE m.event_id=ANY($1) AND `+missingFinalScore+`
			  AND COALESCE(m.finished_at,m.updated_at) BETWEEN now()-interval '30 minutes' AND now()
			  AND `+unsettledPollForMatch+`
			UNION ALL
			SELECT id, true FROM tournament_event WHERE id=ANY($1) AND match_snapshot_incomplete
		) activity GROUP BY event_id`, values, hotBefore)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	activity := make(map[common.EventID]bool, len(eventIDs))
	for rows.Next() {
		var id common.EventID
		var hot bool
		if err := rows.Scan(&id.Value, &hot); err != nil {
			return nil, err
		}
		activity[id] = hot
	}
	return activity, rows.Err()
}

// EventsWithLiveMatches implements competition.LiveMatchCatalog: the ids of
// whichever supplied events have a match in play. One narrow query rather
// than loading every match of every event, because the caller only needs
// the yes/no per event.
func (r *CompetitionRepository) EventsWithLiveMatches(ctx context.Context, eventIDs []common.EventID) ([]common.EventID, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	values := make([]uuid.UUID, len(eventIDs))
	for i, id := range eventIDs {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT DISTINCT event_id FROM esport_match WHERE event_id = ANY($1) AND status = $2`,
		values, competition.MatchRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.EventID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, common.EventID{Value: id})
	}
	return out, rows.Err()
}

func (r *CompetitionRepository) FindMatches(ctx context.Context, eventID common.EventID) ([]competition.Match, error) {
	return r.findMatches(ctx, ` WHERE m.event_id = $1`, eventID.Value)
}

// SaveMatch upserts the match's teams, its stage (deterministic UUID,
// auto-created on demand), and the match row itself (preserving version and
// created_at from any existing row), then fully replaces match_team — all
// inside one transaction, so a failure partway through never leaves the
// match row and its participant rows inconsistent (e.g. match_team deleted
// but not yet re-inserted).
//
//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled; tracked for a future dedicated refactor rather than fixed as a side effect of adding this linter
func (r *CompetitionRepository) SaveMatch(ctx context.Context, m competition.Match) (competition.Match, error) {
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		var providerID, gameID int16
		err := ex.QueryRow(ctx, `SELECT provider_id, game_id FROM tournament_event WHERE id=$1`, m.EventID.Value).
			Scan(&providerID, &gameID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s", competition.ErrEventNotFound, m.EventID.Value)
		}
		if err != nil {
			return err
		}

		if m.FirstTeam != nil {
			team, err := r.canonicalTeam(ctx, gameID, providerID, *m.FirstTeam)
			if err != nil {
				return err
			}
			m.FirstTeam = &team
			if err := r.saveTeam(ctx, gameID, providerID, *m.FirstTeam); err != nil {
				return err
			}
		}
		if m.SecondTeam != nil {
			team, err := r.canonicalTeam(ctx, gameID, providerID, *m.SecondTeam)
			if err != nil {
				return err
			}
			m.SecondTeam = &team
			if err := r.saveTeam(ctx, gameID, providerID, *m.SecondTeam); err != nil {
				return err
			}
		}

		var stageUUID *[16]byte
		if m.Stage != nil {
			if m.Round.Code == "" {
				m.Round = competition.ParsePlayoffRound(*m.Stage, "")
			}
			key := *m.Stage
			if m.StageExternalID != nil {
				key = *m.StageExternalID
			}
			id := common.NameUUID("stage:" + m.EventID.Value.String() + ":" + key)
			externalID := key
			if m.StageExternalID != nil {
				externalID = *m.StageExternalID
			}
			if _, err := ex.Exec(ctx,
				`INSERT INTO event_stage(id, event_id, provider_id, external_id, name) VALUES ($1, $2, $3, $4, $5)
				 ON CONFLICT (event_id,provider_id,external_id) DO UPDATE SET name=excluded.name WHERE event_stage.name IS DISTINCT FROM excluded.name`,
				id, m.EventID.Value, providerID, externalID, *m.Stage); err != nil {
				return err
			}
			var b [16]byte
			copy(b[:], id[:])
			stageUUID = &b
		}

		var firstScore, secondScore *int
		if m.Score != nil {
			firstScore = &m.Score.First
			secondScore = &m.Score.Second
		}
		saved, err := ex.Exec(ctx,
			`INSERT INTO esport_match(id, event_id, stage_id, provider_id, external_id, status, series_kind, series_size,
			    scheduled_at, actual_started_at, finished_at, first_score, second_score, version, created_at, updated_at, result_observed_at,playoff_round,playoff_slot)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,1,now(),now(),CASE WHEN $6::varchar='FINISHED' AND $12::integer IS NOT NULL THEN now() END,$14,$15)
			 ON CONFLICT (id) DO UPDATE SET event_id=excluded.event_id, stage_id=excluded.stage_id,
      playoff_round=excluded.playoff_round, playoff_slot=excluded.playoff_slot,
			   provider_id=excluded.provider_id, external_id=excluded.external_id, status=excluded.status,
			   series_kind=excluded.series_kind, series_size=excluded.series_size, scheduled_at=excluded.scheduled_at,
			   actual_started_at=excluded.actual_started_at,
			   finished_at=CASE WHEN excluded.status='FINISHED' THEN COALESCE(excluded.finished_at,esport_match.finished_at) END,
			   first_score=excluded.first_score, second_score=excluded.second_score,
			   result_observed_at=CASE
			     WHEN excluded.status<>'FINISHED' OR excluded.first_score IS NULL THEN NULL
			     WHEN (esport_match.status,esport_match.first_score,esport_match.second_score,esport_match.series_kind,esport_match.series_size)
			       IS DISTINCT FROM (excluded.status,excluded.first_score,excluded.second_score,excluded.series_kind,excluded.series_size) THEN now()
			     ELSE esport_match.result_observed_at END,
			   version=esport_match.version+1, updated_at=now()
 WHERE (esport_match.event_id,esport_match.stage_id,esport_match.provider_id,esport_match.external_id,esport_match.playoff_round,esport_match.playoff_slot,
        esport_match.status,esport_match.series_kind,esport_match.series_size,esport_match.scheduled_at,
        esport_match.actual_started_at,esport_match.finished_at,esport_match.first_score,esport_match.second_score) IS DISTINCT FROM
       (excluded.event_id,excluded.stage_id,excluded.provider_id,excluded.external_id,excluded.playoff_round,excluded.playoff_slot,
        excluded.status,excluded.series_kind,excluded.series_size,excluded.scheduled_at,
        excluded.actual_started_at,CASE WHEN excluded.status='FINISHED' THEN COALESCE(excluded.finished_at,esport_match.finished_at) END,excluded.first_score,excluded.second_score)`,
			m.ID.Value, m.EventID.Value, stageUUID, providerID, m.ExternalID, m.Status, m.Format.Kind, m.Format.Size,
			m.ScheduledAt, m.ActualStartedAt, m.FinishedAt, firstScore, secondScore, m.Round.Code, m.Round.Slot)
		if err != nil {
			return err
		}

		teamsChanged, err := r.saveMatchDetails(ctx, m)
		if err != nil {
			return err
		}
		detailsOnly := saved.RowsAffected() == 0
		if teamsChanged && (detailsOnly || (m.Status == competition.MatchFinished && m.Score != nil)) {
			// A corrected pairing was not known at the original result time.
			_, err := ex.Exec(ctx, `UPDATE esport_match
 SET version=version+CASE WHEN $2 THEN 1 ELSE 0 END, updated_at=now(),
 result_observed_at=CASE WHEN status='FINISHED' AND first_score IS NOT NULL THEN now() ELSE result_observed_at END
 WHERE id=$1 AND ($2 OR result_observed_at IS DISTINCT FROM now())`,
				m.ID.Value, detailsOnly)
			if err != nil {
				return err
			}
		}
		if !detailsOnly || teamsChanged {
			return r.recordResult(ctx, m, teamsChanged)
		}
		return nil
	})
	if err != nil {
		return competition.Match{}, err
	}
	return m, nil
}

func (r *CompetitionRepository) saveTeam(ctx context.Context, gameID, providerID int16, t competition.Team) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		// COALESCE on both optional columns: a later sync that happens not
		// to carry a location or a crest must not erase the one already
		// stored. Providers are inconsistent about including them, and a
		// logo that disappears from the Mini App every other sync would
		// look like a bug in the Mini App.
		`INSERT INTO team(id, game_id, provider_id, external_id, name, location, logo_url, search_key, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''), $8, now(), now())
		 ON CONFLICT (id) DO UPDATE SET name = excluded.name,
		   location = COALESCE(excluded.location, team.location),
		   logo_url = COALESCE(excluded.logo_url, team.logo_url),
		   search_key = excluded.search_key,
		   updated_at = now()
 WHERE (team.name,team.location,team.logo_url,team.search_key) IS DISTINCT FROM
 (excluded.name,COALESCE(excluded.location,team.location),COALESCE(excluded.logo_url,team.logo_url),excluded.search_key)`,
		t.ID.Value, gameID, providerID, t.ExternalID, t.Name, t.Location, t.LogoURL,
		competition.SearchKeyBlob(t.Name))
	return err
}

const finalSeriesScoreSQL = `CASE mm.series_kind
     WHEN 'FIXED_MAPS' THEN mm.first_score+mm.second_score=mm.series_size
     WHEN 'BEST_OF' THEN greatest(mm.first_score,mm.second_score)=mm.series_size/2+1 AND mm.first_score<>mm.second_score
     WHEN 'FIRST_TO' THEN greatest(mm.first_score,mm.second_score)=mm.series_size AND mm.first_score<>mm.second_score
     ELSE false END`

// The last ten meetings can fall outside both teams' last ten series.
const matchFactsSQL = `
WITH target AS (
 SELECT m.id, m.event_id, e.game_id, least($5::timestamptz,statement_timestamp(), m.scheduled_at, m.actual_started_at) AS cutoff
 FROM esport_match m JOIN tournament_event e ON e.id=m.event_id
 WHERE m.id=$1 AND m.event_id=$2
), played AS (
 SELECT s.side, mm.id, mm.event_id=t.event_id AS same_event, other.team_id=$4 AS against_second,
        coalesce(mm.actual_started_at,mm.scheduled_at,mm.finished_at) AS played_at,
        CASE WHEN mt.position=1 THEN mm.first_score-mm.second_score ELSE mm.second_score-mm.first_score END AS margin
 FROM (VALUES (1,$3::uuid),(2,$4::uuid)) s(side,team_id)
 JOIN match_team mt ON mt.team_id=s.team_id
 JOIN match_team other ON other.match_id=mt.match_id AND other.position<>mt.position
 JOIN esport_match mm ON mm.id=mt.match_id
 JOIN tournament_event e ON e.id=mm.event_id
 JOIN target t ON t.game_id=e.game_id AND t.id<>mm.id
 WHERE mm.status='FINISHED' AND mm.first_score IS NOT NULL AND mm.second_score IS NOT NULL
 AND coalesce(mm.actual_started_at,mm.scheduled_at,mm.finished_at)<t.cutoff
 AND (mm.finished_at IS NULL OR mm.finished_at<t.cutoff)
 AND coalesce(mm.result_observed_at,mm.updated_at)<t.cutoff
 AND ($5::timestamptz IS NULL OR (mm.updated_at<t.cutoff AND mm.result_observed_at<t.cutoff))
 AND ` + finalSeriesScoreSQL + `
), samples AS (
 SELECT side AS slot, margin FROM played WHERE same_event
 UNION ALL (SELECT 3, margin FROM played WHERE side=1 ORDER BY played_at DESC,id LIMIT 10)
 UNION ALL (SELECT 4, margin FROM played WHERE side=2 ORDER BY played_at DESC,id LIMIT 10)
 UNION ALL (SELECT 5, margin FROM played WHERE side=1 AND against_second ORDER BY played_at DESC,id LIMIT 10)
)
SELECT slot, count(*) FILTER (WHERE margin>0), count(*) FILTER (WHERE margin<0), count(*) FILTER (WHERE margin=0)
FROM samples GROUP BY slot`

func (r *CompetitionRepository) MatchFacts(ctx context.Context, m *competition.Match) (competition.MatchFacts, error) {
	return r.matchFactsAt(ctx, m, nil)
}

func (r *CompetitionRepository) matchFactsAt(ctx context.Context, m *competition.Match, at *time.Time) (competition.MatchFacts, error) {
	var facts competition.MatchFacts
	var first, second *uuid.UUID
	if m.FirstTeam != nil {
		first = &m.FirstTeam.ID.Value
	}
	if m.SecondTeam != nil {
		second = &m.SecondTeam.ID.Value
	}
	if first == nil && second == nil {
		return facts, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, matchFactsSQL, m.ID.Value, m.EventID.Value, first, second, at)
	if err != nil {
		return facts, err
	}
	defer rows.Close()
	slots := [...]*competition.TeamBalance{&facts.FirstEventBalance, &facts.SecondEventBalance, &facts.FirstForm, &facts.SecondForm, &facts.HeadToHead}
	for rows.Next() {
		var slot int
		var b competition.TeamBalance
		if err := rows.Scan(&slot, &b.Wins, &b.Losses, &b.Draws); err != nil {
			return competition.MatchFacts{}, err
		}
		*slots[slot-1] = b
	}
	return facts, rows.Err()
}
