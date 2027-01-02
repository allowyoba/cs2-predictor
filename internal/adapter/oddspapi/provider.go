// Package oddspapi reads prematch correct-score prices, with a shared persistent quota.
package oddspapi

import (
	"context"
	"cybersport-predictor/internal/platform/quota"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

const (
	oddsCacheTTL       = time.Hour
	fixtureCacheTTL    = 2 * time.Hour
	dailyRequests      = 7
	lateRequestReserve = 2
)

var errOddsBudget = prediction.ErrOddsQuota

type Provider struct {
	Metrics    interface{ RecordOddsFetch(string) }
	BaseURL    string
	Key        string
	Bookmaker  string
	Client     *http.Client
	Cache      enrichment.APICache
	Clock      common.Clock
	mu         sync.Mutex
	quotaDay   time.Time
	quotaLimit int
}

type fixture struct {
	ID         string               `json:"fixtureId"`
	First      string               `json:"participant1Name"`
	Second     string               `json:"participant2Name"`
	Tournament int                  `json:"tournamentId"`
	Sport      int                  `json:"sportId"`
	Status     int                  `json:"statusId"`
	Start      time.Time            `json:"startTime"`
	Odds       map[string]bookmaker `json:"bookmakerOdds"`
}
type bookmaker struct {
	Active    bool              `json:"bookmakerIsActive"`
	Suspended bool              `json:"suspended"`
	Markets   map[string]market `json:"markets"`
}
type market struct {
	Active   bool               `json:"marketActive"`
	Outcomes map[string]outcome `json:"outcomes"`
}
type outcome struct {
	Players map[string]selection `json:"players"`
}
type selection struct {
	Active bool    `json:"active"`
	Price  float64 `json:"price"`
}

func (p *Provider) MatchOdds(ctx context.Context, m competition.Match, game competition.GameCode) (*prediction.OddsSnapshot, error) {
	quotes, err := p.MatchOddsBatch(ctx, []competition.Match{m}, game)
	return quotes[m.ID], err
}

func pricedSnapshot(priced []fixture, chosen fixture, m competition.Match, sport int, now time.Time, reversed bool, bookie string) (*prediction.OddsSnapshot, string) {
	var pricedMatch *fixture
	for i := range priced {
		f := &priced[i]
		if f.ID != chosen.ID || f.Sport != sport {
			continue
		}
		if pricedMatch != nil {
			return nil, "fixture_ambiguous"
		}
		pricedMatch = f
	}
	if pricedMatch == nil {
		return nil, "priced_fixture_missing"
	}
	f := *pricedMatch
	if f.Tournament != chosen.Tournament || f.Status != 0 || !f.Start.After(now) {
		return nil, "fixture_changed"
	}
	_, rev, reason := matchingFixture([]fixture{f}, m, sport)
	if reason != "" || rev != reversed {
		return nil, "fixture_changed"
	}
	return snapshot(f, bookie, m.Format, reversed)
}

func normalize(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

func (f fixture) orientation(first, second string) (reversed, matches bool) {
	a := normalize(f.First)
	if a != first && a != second {
		return false, false
	}
	b := normalize(f.Second)
	return a == second, a == first && b == second || a == second && b == first
}

func matchingFixture(fixtures []fixture, m competition.Match, sport int) (fixture, bool, string) {
	first, second := normalize(m.FirstTeam.Name), normalize(m.SecondTeam.Name)
	if first == "" || second == "" || first == second {
		return fixture{}, false, "fixture_invalid"
	}
	var found fixture
	var reversed, matched, scheduled, pair bool
	for _, f := range fixtures {
		if f.Sport != sport || f.Status != 0 {
			continue
		}
		inWindow := f.Start.Sub(*m.ScheduledAt).Abs() <= 30*time.Minute
		scheduled = scheduled || inWindow
		reverse, sameTeams := f.orientation(first, second)
		if !sameTeams {
			continue
		}
		pair = true
		if !inWindow {
			continue
		}
		if matched {
			return fixture{}, false, "fixture_ambiguous"
		}
		found, reversed, matched = f, reverse, true
	}
	switch {
	case matched:
		return found, reversed, ""
	case pair:
		return fixture{}, false, "fixture_schedule_mismatch"
	case scheduled:
		return fixture{}, false, "fixture_teams_unmatched"
	default:
		return fixture{}, false, "fixture_missing"
	}
}

// The ids were checked against /v4/markets; map markets are deliberately excluded.
func snapshot(f fixture, name string, format competition.SeriesFormat, reversed bool) (*prediction.OddsSnapshot, string) {
	b, ok := f.Odds[name]
	if !ok {
		return nil, "bookmaker_missing"
	}
	if !b.Active || b.Suspended {
		return nil, "bookmaker_suspended"
	}
	marketID, mapping := scoreMarket(f.Sport, format)
	possible := format.PossibleScores()
	market, ok := b.Markets[marketID]
	if !ok {
		return nil, "market_missing"
	}
	if !market.Active {
		return nil, "market_suspended"
	}
	result := &prediction.OddsSnapshot{FixtureID: f.ID, Bookmaker: name, FormatKind: format.Kind, FormatSize: format.Size, Prices: map[string]int{}}
	for id, score := range mapping {
		price, ok := market.Outcomes[id].Players["0"]
		if !ok || !validPrice(price) || !format.IsFinalScore(score) {
			continue
		}
		if reversed {
			score.First, score.Second = score.Second, score.First
		}
		result.Prices[score.String()] = int(math.Round(price.Price * 100))
	}
	if !result.Complete(possible) {
		return nil, "market_incomplete"
	}
	return result, ""
}

func (p *Provider) cachedResponse(ctx context.Context, key string, now time.Time) ([]byte, time.Time, error) {
	if cache, ok := p.Cache.(interface {
		CachedResponseWithExpiry(context.Context, string, time.Time) ([]byte, time.Time, error)
	}); ok {
		body, expires, err := cache.CachedResponseWithExpiry(ctx, key, now)
		if !expires.IsZero() {
			ttl := oddsCacheTTL
			if strings.HasPrefix(key, "ODDSPAPI:fixtures?") {
				ttl = fixtureCacheTTL
			}
			expires = expires.Add(-ttl)
		}
		return body, expires, err
	}
	body, err := p.Cache.CachedResponse(ctx, key, now)
	return body, time.Time{}, err
}

func (p *Provider) cachedResponseSince(ctx context.Context, key string, now, cutoff time.Time) ([]byte, time.Time, error) {
	body, observedAt, err := p.cachedResponse(ctx, key, now)
	if observedAt.After(now) || observedAt.Before(cutoff) || (!strings.HasPrefix(key, "ODDSPAPI:fixtures?") && !observedAt.IsZero() && now.Sub(observedAt) > prediction.MarketMaxAge) {
		return nil, time.Time{}, err
	}
	return body, observedAt, err
}

func (p *Provider) getObserved(ctx context.Context, path string, params url.Values, out any, observedAt *time.Time, nearStart bool, minObservedAt time.Time) error {
	result := "error"
	defer func() {
		if p.Metrics != nil {
			p.Metrics.RecordOddsFetch(result)
		}
	}()
	now := p.Clock.Now().UTC()
	cacheKey := "ODDSPAPI:" + path + "?" + params.Encode()
	cached, cachedAt, err := p.cachedResponseSince(ctx, cacheKey, now, minObservedAt)
	if err != nil {
		return err
	}
	if len(cached) > 0 {
		result = "cache_hit"
		if observedAt != nil {
			*observedAt = cachedAt
		}
		err := json.Unmarshal(cached, out)
		if err != nil {
			result = "cache_invalid"
		}
		return err
	}
	if err := p.authorize(ctx, now, nearStart); err != nil {
		result = "cooldown"
		if errors.Is(err, errOddsBudget) {
			result = "quota_exhausted"
		}
		return err
	}
	params.Set("apiKey", p.Key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.BaseURL, "/")+"/"+path+"?"+params.Encode(), nil)
	if err != nil {
		return errors.New("invalid oddspapi request")
	}
	resp, err := p.Client.Do(req)
	// Transport errors include the URL, which carries the API key.
	if err != nil {
		p.deferRequests(ctx, now.Add(15*time.Minute))
		return fmt.Errorf("oddspapi request failed: %w", prediction.ErrOddsDeferred)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		p.deferRequests(ctx, quota.RetryAt(resp.Header.Get("Retry-After"), now, oddsBackoff(resp.StatusCode)))
		return fmt.Errorf("oddspapi HTTP %d: %w", resp.StatusCode, prediction.ErrOddsDeferred)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return errors.New("read oddspapi response failed")
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("invalid oddspapi response")
	}
	receivedAt := p.Clock.Now().UTC()
	if observedAt != nil {
		*observedAt = receivedAt
	}
	err = p.Cache.CacheResponse(ctx, cacheKey, body, receivedAt.Add(responseTTL(path)))
	if err == nil {
		result = "fetched"
	}
	return err
}

func responseTTL(path string) time.Duration {
	if path == "fixtures" {
		return fixtureCacheTTL
	}
	return oddsCacheTTL
}

func validPrice(price selection) bool {
	return price.Active && !math.IsNaN(price.Price) && !math.IsInf(price.Price, 0) && price.Price > 1 && price.Price <= 100000
}

func scoreMarket(sport int, format competition.SeriesFormat) (string, map[string]competition.MatchScore) {
	prefix := strconv.Itoa(sport)
	marketID := prefix + "57"
	scores := []competition.MatchScore{{First: 2, Second: 0}, {First: 2, Second: 1}, {First: 3, Second: 0}, {First: 3, Second: 1}, {First: 3, Second: 2}, {First: 0, Second: 2}, {First: 1, Second: 2}, {First: 0, Second: 3}, {First: 1, Second: 3}, {First: 2, Second: 3}}
	firstID, _ := strconv.Atoi(marketID)
	mapping := map[string]competition.MatchScore{}
	for i, score := range scores {
		mapping[strconv.Itoa(firstID+i)] = score
	}
	possible := format.PossibleScores()
	if len(possible) == 2 && possible[0].First+possible[0].Second == 1 {
		marketID = prefix + "1"
		mapping = map[string]competition.MatchScore{prefix + "1": {First: 1}, prefix + "2": {Second: 1}}
	}

	if format.Kind == competition.FixedMaps && format.Size == 2 {
		marketID = "167601"
		if sport == 17 {
			marketID = "178077"
		}
		start, _ := strconv.Atoi(marketID)
		mapping = map[string]competition.MatchScore{strconv.Itoa(start): {First: 2}, strconv.Itoa(start + 1): {First: 1, Second: 1}, strconv.Itoa(start + 2): {Second: 2}}
	}
	return marketID, mapping
}

func (p *Provider) deferRequests(ctx context.Context, until time.Time) {
	if store, ok := p.Cache.(interface {
		DeferProvider(context.Context, string, time.Time) error
	}); ok {
		_ = store.DeferProvider(ctx, "ODDSPAPI", until)
	}
}
func oddsBackoff(status int) time.Duration {
	switch status {
	case 401, 402, 403:
		return 24 * time.Hour
	case 429:
		return time.Hour
	default:
		return 15 * time.Minute
	}
}

// reserveRequest runs under the batch mutex. Persistent quota counters only increase within a UTC day.
func (p *Provider) reserveRequest(ctx context.Context, now time.Time, nearStart bool) error {
	dailyLimit := dailyRequests
	if !nearStart {
		dailyLimit -= lateRequestReserve
	}
	day := now.UTC().Truncate(24 * time.Hour)
	if p.quotaDay.Equal(day) && dailyLimit <= p.quotaLimit {
		return errors.Join(prediction.ErrOddsDeferred, errOddsBudget)
	}
	if backoff, ok := p.Cache.(interface {
		ProviderBackoff(context.Context, string, time.Time) (bool, error)
	}); ok {
		blocked, err := backoff.ProviderBackoff(ctx, "ODDSPAPI", now)
		if err != nil {
			return err
		}
		if blocked {
			return prediction.ErrOddsDeferred
		}
	}
	allowed, err := p.Cache.ReserveRequest(ctx, "ODDSPAPI", now, 220, dailyLimit)
	if err != nil {
		return err
	}
	if !allowed {
		p.quotaDay, p.quotaLimit = day, dailyLimit
		return errors.Join(prediction.ErrOddsDeferred, errOddsBudget)
	}
	return nil
}

// checkAccount uses the unmetered endpoint. Keep the local reservation on failure.
func (p *Provider) checkAccount(ctx context.Context, now time.Time) error {
	u := strings.TrimRight(p.BaseURL, "/") + "/account?" + url.Values{"apiKey": {p.Key}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return prediction.ErrOddsDeferred
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		p.deferRequests(ctx, now.Add(15*time.Minute))
		return prediction.ErrOddsDeferred
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		p.deferRequests(ctx, quota.RetryAt(resp.Header.Get("Retry-After"), now, oddsBackoff(resp.StatusCode)))
		return prediction.ErrOddsDeferred
	}
	var account struct {
		Subscriptions []struct {
			Active bool  `json:"is_active"`
			Renew  *bool `json:"auto_renew"`
			Plan   string
			Limit  *int `json:"request_limit"`
			Count  *int `json:"request_count"`
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&account) != nil || len(account.Subscriptions) != 1 {
		return prediction.ErrOddsDeferred
	}
	s := account.Subscriptions[0]
	if !s.Active || s.Renew == nil || *s.Renew || s.Plan != "free" || s.Limit == nil || s.Count == nil || *s.Count < 0 {
		return prediction.ErrOddsDeferred
	}
	if *s.Count >= min(*s.Limit, 220) {
		p.deferRequests(ctx, time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC))
		return errors.Join(prediction.ErrOddsDeferred, errOddsBudget)
	}
	return nil
}

func (p *Provider) authorize(ctx context.Context, now time.Time, nearStart bool) error {
	if err := p.reserveRequest(ctx, now, nearStart); err != nil {
		return err
	}
	return p.checkAccount(ctx, now)
}
