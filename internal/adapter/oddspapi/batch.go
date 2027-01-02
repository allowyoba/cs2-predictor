package oddspapi

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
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
	return p.MatchOddsBatchWithReasons(ctx, matches, game, nil)
}

func (p *Provider) MatchOddsBatchWithReasons(ctx context.Context, matches []competition.Match, game competition.GameCode, reasons map[common.MatchID]string) (map[common.MatchID]*prediction.OddsSnapshot, error) {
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
	fixtures, err := p.fixtures(ctx, sport, now, startsWithinHour(matches[0], now))
	if err != nil {
		return quotes, err
	}
	targets := oddsTargets(matches, fixtures, sport, now, quotes, reasons)
	ids := make([]int, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		first, second := targets[ids[i]][0].match.ScheduledAt, targets[ids[j]][0].match.ScheduledAt
		if !first.Equal(*second) {
			return first.Before(*second)
		}
		return ids[i] < ids[j]
	})
	pending := []int{}
	for _, id := range ids {
		priced, observedAt, found, err := p.cachedTournament(ctx, sport, id, now, quoteCutoff(targets[id], now))
		if err != nil {
			return quotes, err
		}
		if !found {
			pending = append(pending, id)
			continue
		}
		p.applyQuotes(targets[id], priced, sport, now, observedAt, quotes, reasons)
	}
	err = p.refreshTournaments(ctx, pending, targets, sport, now, quotes, reasons)
	return quotes, err
}

func (p *Provider) refreshTournaments(ctx context.Context, pending []int, targets map[int][]quoteTarget, sport int, now time.Time, quotes map[common.MatchID]*prediction.OddsSnapshot, reasons map[common.MatchID]string) error {
	for start := 0; start < len(pending); start += 3 {
		batch := pending[start:min(start+3, len(pending))]
		var cutoff time.Time
		for _, id := range batch {
			if required := quoteCutoff(targets[id], now); required.After(cutoff) {
				cutoff = required
			}
		}
		priced, observedAt, err := p.fetchTournaments(ctx, batch, cutoff)
		if err != nil {
			return err
		}
		for _, id := range batch {
			if err := p.cacheTournament(ctx, sport, id, priced, now, observedAt); err != nil {
				return err
			}
			p.applyQuotes(targets[id], priced, sport, now, observedAt, quotes, reasons)
		}
	}
	return nil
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
func (p *Provider) fixtures(ctx context.Context, sport int, now time.Time, nearStart bool) ([]fixture, error) {
	params := url.Values{"sportId": {strconv.Itoa(sport)}, "from": {now.Truncate(24 * time.Hour).Format(time.RFC3339)}, "to": {now.Truncate(24 * time.Hour).Add(7 * 24 * time.Hour).Format(time.RFC3339)}, "statusId": {"0"}, "language": {"en"}}
	var fixtures []fixture
	err := p.getObserved(ctx, "fixtures", params, &fixtures, nil, nearStart, time.Time{})
	return fixtures, err
}
func oddsTargets(matches []competition.Match, fixtures []fixture, sport int, now time.Time, quotes map[common.MatchID]*prediction.OddsSnapshot, reasons map[common.MatchID]string) map[int][]quoteTarget {
	targets := map[int][]quoteTarget{}
	for _, m := range matches {
		if !m.ParticipantsKnown() || m.ScheduledAt == nil || !m.ScheduledAt.After(now) {
			quotes[m.ID] = nil
			continue
		}
		chosen, reversed, reason := matchingFixture(fixtures, m, sport)
		if reason == "" && (strings.TrimSpace(chosen.ID) == "" || chosen.Tournament <= 0 || !chosen.Start.After(now)) {
			reason = "fixture_invalid"
		}
		if reason != "" {
			if reasons != nil {
				reasons[m.ID] = reason
			}
			quotes[m.ID] = nil
			continue
		}
		targets[chosen.Tournament] = append(targets[chosen.Tournament], quoteTarget{m, chosen, reversed})
	}
	return targets
}
func (p *Provider) applyQuotes(targets []quoteTarget, priced []fixture, sport int, now, observedAt time.Time, quotes map[common.MatchID]*prediction.OddsSnapshot, reasons map[common.MatchID]string) {
	if observedAt.After(now) {
		now = observedAt
	}
	for _, target := range targets {
		// A slow response must not turn a live price into a pre-match quote.
		if observedAt.IsZero() || !observedAt.Before(*target.match.ScheduledAt) || !observedAt.Before(target.fixture.Start) {
			quotes[target.match.ID] = nil
			if reasons != nil {
				reasons[target.match.ID] = "market_unavailable"
			}
			continue
		}
		q, reason := pricedSnapshot(priced, target.fixture, target.match, sport, now, target.reversed, p.Bookmaker)
		if q != nil {
			q.ObservedAt = observedAt
		}
		if reasons != nil && reason != "" {
			reasons[target.match.ID] = reason
		}
		quotes[target.match.ID] = q
	}
}
func (p *Provider) fetchTournaments(ctx context.Context, ids []int, cutoff time.Time) ([]fixture, time.Time, error) {
	ids = append([]int(nil), ids...)
	sort.Ints(ids)
	values := make([]string, len(ids))
	for i, id := range ids {
		values[i] = strconv.Itoa(id)
	}
	params := url.Values{"tournamentIds": {strings.Join(values, ",")}, "bookmaker": {p.Bookmaker}, "verbosity": {"3"}, "language": {"en"}}
	var priced []fixture
	var observedAt time.Time
	err := p.getObserved(ctx, "odds-by-tournaments", params, &priced, &observedAt, !cutoff.IsZero(), cutoff)
	return priced, observedAt, err
}
func (p *Provider) tournamentKey(sport, id int) string {
	return "ODDSPAPI:TOURNAMENT:" + strconv.Itoa(sport) + ":" + p.Bookmaker + ":" + strconv.Itoa(id)
}
func (p *Provider) cachedTournament(ctx context.Context, sport, id int, now, cutoff time.Time) ([]fixture, time.Time, bool, error) {
	raw, observedAt, err := p.cachedResponseSince(ctx, p.tournamentKey(sport, id), now, cutoff)
	if err != nil || len(raw) == 0 {
		return nil, time.Time{}, false, err
	}
	var priced []fixture
	err = json.Unmarshal(raw, &priced)
	return priced, observedAt, true, err
}
func (p *Provider) cacheTournament(ctx context.Context, sport, id int, priced []fixture, now, observedAt time.Time) error {
	if observedAt.IsZero() {
		// Do not manufacture freshness for undated boards.
		return nil
	}
	expires := observedAt.Add(oddsCacheTTL)
	if !expires.After(now) {
		return nil
	}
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
	return p.Cache.CacheResponse(ctx, p.tournamentKey(sport, id), raw, expires)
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
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].ScheduledAt.Before(*out[j].ScheduledAt)
	})
	return out
}

func startsWithinHour(match competition.Match, now time.Time) bool {
	return match.ScheduledAt.Sub(now) <= time.Hour
}

// A cached market observed before the final hour cannot satisfy a late lock.
func quoteCutoff(targets []quoteTarget, now time.Time) time.Time {
	var cutoff time.Time
	for _, target := range targets {
		required := target.match.ScheduledAt.Add(-time.Hour)
		if !required.After(now) && required.After(cutoff) {
			cutoff = required
		}
	}
	return cutoff
}
