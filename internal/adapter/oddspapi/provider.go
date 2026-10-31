// Package oddspapi reads prematch correct-score prices, with a shared persistent quota.
package oddspapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
)

type Provider struct {
	Metrics   interface{ RecordOddsFetch(string) }
	BaseURL   string
	Key       string
	Bookmaker string
	Client    *http.Client
	Cache     enrichment.APICache
	Clock     common.Clock
	mu        sync.Mutex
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
	p.mu.Lock()
	defer p.mu.Unlock()
	sport := 0
	switch game {
	case competition.GameCS2:
		sport = 17
	case competition.GameDota2:
		sport = 16
	default:
		return nil, nil
	}
	if !m.ParticipantsKnown() || m.ScheduledAt == nil || !m.ScheduledAt.After(p.Clock.Now()) {
		return nil, nil
	}
	now := p.Clock.Now().UTC()
	params := url.Values{"sportId": {strconv.Itoa(sport)}, "from": {now.Truncate(24 * time.Hour).Format(time.RFC3339)}, "to": {now.Truncate(24 * time.Hour).Add(7 * 24 * time.Hour).Format(time.RFC3339)}, "statusId": {"0"}, "language": {"en"}}
	var fixtures []fixture
	if err := p.get(ctx, "fixtures", params, 24*time.Hour, &fixtures); err != nil {
		return nil, err
	}
	chosen, reversed, ok := findFixture(fixtures, m, sport)
	if !ok {
		return nil, nil
	}
	ids := batchIDs(fixtures, chosen.Tournament)
	params = url.Values{"tournamentIds": {ids}, "bookmaker": {p.Bookmaker}, "verbosity": {"3"}, "language": {"en"}}
	var priced []fixture
	if err := p.get(ctx, "odds-by-tournaments", params, 8*time.Hour, &priced); err != nil {
		return nil, err
	}
	return pricedSnapshot(priced, chosen, m, sport, now, reversed, p.Bookmaker), nil
}

func pricedSnapshot(priced []fixture, chosen fixture, m competition.Match, sport int, now time.Time, reversed bool, bookie string) *prediction.OddsSnapshot {
	for _, f := range priced {
		if f.ID != chosen.ID || f.Status != 0 || f.Sport != sport || !f.Start.After(now) {
			continue
		}
		// Recheck orientation against this payload: names and schedule can be corrected.
		_, rev, valid := findFixture([]fixture{f}, m, sport)
		if !valid || rev != reversed {
			return nil
		}
		return snapshot(f, bookie, m.Format, reversed)
	}
	return nil
}

func normalize(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

func findFixture(fixtures []fixture, m competition.Match, sport int) (fixture, bool, bool) {
	var found fixture
	reversed := false
	count := 0
	for _, f := range fixtures {
		if f.Sport != sport || f.Status != 0 || f.Start.Sub(*m.ScheduledAt) > 30*time.Minute || m.ScheduledAt.Sub(f.Start) > 30*time.Minute {
			continue
		}
		first, second := normalize(m.FirstTeam.Name), normalize(m.SecondTeam.Name)
		if first == "" || second == "" || first == second {
			continue
		}
		direct := normalize(f.First) == first && normalize(f.Second) == second
		reverse := normalize(f.First) == second && normalize(f.Second) == first
		if direct || reverse {
			found = f
			reversed = reverse
			count++
		}
	}
	return found, reversed, count == 1
}

func batchIDs(fixtures []fixture, wanted int) string {
	seen := map[int]bool{wanted: true}
	ids := []int{wanted}
	sort.Slice(fixtures, func(i, j int) bool { return fixtures[i].Start.Before(fixtures[j].Start) })
	for _, f := range fixtures {
		if len(ids) == 3 {
			break
		}
		if !seen[f.Tournament] {
			ids = append(ids, f.Tournament)
			seen[f.Tournament] = true
		}
	}
	sort.Ints(ids)
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = strconv.Itoa(id)
	}
	return strings.Join(out, ",")
}

// The ids were checked against /v4/markets; map markets are deliberately excluded.
func snapshot(f fixture, name string, format competition.SeriesFormat, reversed bool) *prediction.OddsSnapshot {
	b, ok := f.Odds[name]
	if !ok || !b.Active || b.Suspended {
		return nil
	}
	marketID, mapping := scoreMarket(f.Sport, format)
	possible := format.PossibleScores()
	market, ok := b.Markets[marketID]
	if !ok || !market.Active {
		return nil
	}
	result := &prediction.OddsSnapshot{FixtureID: f.ID, Bookmaker: name, FormatKind: format.Kind, FormatSize: format.Size, Prices: map[string]int{}}
	for id, score := range mapping {
		price, ok := market.Outcomes[id].Players["0"]
		if !ok || !validPrice(price) {
			continue
		}
		if reversed {
			score.First, score.Second = score.Second, score.First
		}
		result.Prices[score.String()] = int(math.Round(price.Price * 100))
	}
	if !result.Complete(possible) {
		return nil
	}
	return result
}

func (p *Provider) get(ctx context.Context, path string, params url.Values, ttl time.Duration, out any) error {
	result := "error"
	defer func() {
		if p.Metrics != nil {
			p.Metrics.RecordOddsFetch(result)
		}
	}()
	now := p.Clock.Now().UTC()
	cacheKey := "ODDSPAPI:" + path + "?" + params.Encode()
	cached, err := p.Cache.CachedResponse(ctx, cacheKey, now)
	if err != nil {
		return err
	}
	if len(cached) > 0 {
		result = "cache_hit"
		err := json.Unmarshal(cached, out)
		if err != nil {
			result = "cache_invalid"
		}
		return err
	}
	allowed, err := p.Cache.ReserveRequest(ctx, "ODDSPAPI", now, 220, 7)
	if err != nil {
		return err
	}
	if !allowed {
		result = "quota_exhausted"
		return errors.New("oddspapi request budget exhausted")
	}
	params.Set("apiKey", p.Key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.BaseURL, "/")+"/"+path+"?"+params.Encode(), nil)
	if err != nil {
		return errors.New("invalid oddspapi request")
	}
	resp, err := p.Client.Do(req)
	// Transport errors include the URL, which carries the API key.
	if err != nil {
		return errors.New("oddspapi request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oddspapi HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return errors.New("read oddspapi response failed")
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("invalid oddspapi response")
	}
	err = p.Cache.CacheResponse(ctx, cacheKey, body, now.Add(ttl))
	if err == nil {
		result = "fetched"
	}
	return err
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
