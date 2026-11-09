package oddspapi

import (
	"context"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type quoteTarget struct {
	match    competition.Match
	fixture  fixture
	reversed bool
}

func (p *Provider) MatchOddsBatch(ctx context.Context, matches []competition.Match, game competition.GameCode) (map[common.MatchID]*prediction.OddsSnapshot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	quotes := map[common.MatchID]*prediction.OddsSnapshot{}
	sport := oddsSport(game)
	if sport == 0 {
		return quotes, nil
	}
	now := p.Clock.Now().UTC()
	matches = eligibleOddsMatches(matches, now, quotes)
	if len(matches) == 0 {
		return quotes, nil
	}
	fixtures, err := p.fixtures(ctx, sport, now)
	if err != nil {
		return quotes, err
	}
	targets := oddsTargets(matches, fixtures, sport, now, quotes)
	ids := make([]int, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	pending := []int{}
	for _, id := range ids {
		priced, found, err := p.cachedTournament(ctx, sport, id, now)
		if err != nil {
			return quotes, err
		}
		if !found {
			pending = append(pending, id)
			continue
		}
		p.applyQuotes(targets[id], priced, sport, now, quotes)
	}
	for start := 0; start < len(pending); start += 3 {
		batch := pending[start:min(start+3, len(pending))]
		priced, err := p.fetchTournaments(ctx, batch)
		if err != nil {
			return quotes, err
		}
		for _, id := range batch {
			if err := p.cacheTournament(ctx, sport, id, priced, now); err != nil {
				return quotes, err
			}
			p.applyQuotes(targets[id], priced, sport, now, quotes)
		}
	}
	return quotes, nil
}
func oddsSport(game competition.GameCode) int {
	switch game {
	case competition.GameCS2:
		return 17
	case competition.GameDota2:
		return 16
	default:
		return 0
	}
}
func (p *Provider) fixtures(ctx context.Context, sport int, now time.Time) ([]fixture, error) {
	params := url.Values{"sportId": {strconv.Itoa(sport)}, "from": {now.Truncate(24 * time.Hour).Format(time.RFC3339)}, "to": {now.Truncate(24 * time.Hour).Add(7 * 24 * time.Hour).Format(time.RFC3339)}, "statusId": {"0"}, "language": {"en"}}
	var fixtures []fixture
	err := p.get(ctx, "fixtures", params, &fixtures)
	return fixtures, err
}
func oddsTargets(matches []competition.Match, fixtures []fixture, sport int, now time.Time, quotes map[common.MatchID]*prediction.OddsSnapshot) map[int][]quoteTarget {
	targets := map[int][]quoteTarget{}
	for _, m := range matches {
		if !m.ParticipantsKnown() || m.ScheduledAt == nil || !m.ScheduledAt.After(now) {
			quotes[m.ID] = nil
			continue
		}
		chosen, reversed, ok := findFixture(fixtures, m, sport)
		if !ok {
			quotes[m.ID] = nil
			continue
		}
		targets[chosen.Tournament] = append(targets[chosen.Tournament], quoteTarget{m, chosen, reversed})
	}
	return targets
}
func (p *Provider) applyQuotes(targets []quoteTarget, priced []fixture, sport int, now time.Time, quotes map[common.MatchID]*prediction.OddsSnapshot) {
	for _, target := range targets {
		q := pricedSnapshot(priced, target.fixture, target.match, sport, now, target.reversed, p.Bookmaker)
		if q != nil {
			q.ObservedAt = now
		}
		quotes[target.match.ID] = q
	}
}
func (p *Provider) fetchTournaments(ctx context.Context, ids []int) ([]fixture, error) {
	values := make([]string, len(ids))
	for i, id := range ids {
		values[i] = strconv.Itoa(id)
	}
	params := url.Values{"tournamentIds": {strings.Join(values, ",")}, "bookmaker": {p.Bookmaker}, "verbosity": {"3"}, "language": {"en"}}
	var priced []fixture
	err := p.get(ctx, "odds-by-tournaments", params, &priced)
	return priced, err
}
func (p *Provider) tournamentKey(sport, id int) string {
	return "ODDSPAPI:TOURNAMENT:" + strconv.Itoa(sport) + ":" + p.Bookmaker + ":" + strconv.Itoa(id)
}
func (p *Provider) cachedTournament(ctx context.Context, sport, id int, now time.Time) ([]fixture, bool, error) {
	raw, err := p.Cache.CachedResponse(ctx, p.tournamentKey(sport, id), now)
	if err != nil || len(raw) == 0 {
		return nil, false, err
	}
	var priced []fixture
	err = json.Unmarshal(raw, &priced)
	return priced, true, err
}
func (p *Provider) cacheTournament(ctx context.Context, sport, id int, priced []fixture, now time.Time) error {
	subset := []fixture{}
	for _, f := range priced {
		if f.Tournament == id && f.Sport == sport {
			subset = append(subset, f)
		}
	}
	raw, err := json.Marshal(subset)
	if err != nil {
		return err
	}
	return p.Cache.CacheResponse(ctx, p.tournamentKey(sport, id), raw, now.Add(time.Hour))
}

func eligibleOddsMatches(matches []competition.Match, now time.Time, quotes map[common.MatchID]*prediction.OddsSnapshot) []competition.Match {
	out := []competition.Match{}
	for _, m := range matches {
		if m.ParticipantsKnown() && m.ScheduledAt != nil && m.ScheduledAt.After(now) {
			out = append(out, m)
		} else {
			quotes[m.ID] = nil
		}
	}
	return out
}
