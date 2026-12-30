package oddsmodel

import (
	"math"
	"sort"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/competition"
)

// WinnerLine contains decimal prices in local team order. It is never a correct-score quote.
type WinnerLine struct {
	Provider, Bookmaker, EventID, Tournament, Market string
	UpdatedAt, ReceivedAt                            time.Time
	First, Second, Draw                              float64
}

type OutcomeProbabilities map[competition.Outcome]float64

func outcomeOrder() [3]competition.Outcome {
	return [...]competition.Outcome{competition.OutcomeFirst, competition.OutcomeSecond, competition.OutcomeDraw}
}

func (l WinnerLine) fair(draw bool) OutcomeProbabilities {
	prices := OutcomeProbabilities{competition.OutcomeFirst: l.First, competition.OutcomeSecond: l.Second}
	if draw {
		if l.Market != "h2h_3_way" {
			return nil
		}
		prices[competition.OutcomeDraw] = l.Draw
	} else if l.Market != "h2h" || l.Draw != 0 {
		return nil
	}
	sum := 0.0
	for _, k := range outcomeOrder() {
		price, ok := prices[k]
		if !ok {
			continue
		}
		if !(price > 1) || math.IsInf(price, 0) {
			return nil
		}
		prices[k] = 1 / price
		sum += prices[k]
	}
	for k := range prices {
		prices[k] /= sum
	}
	return prices
}

func (l WinnerLine) eligible(at time.Time) bool {
	return l.EventID != "" && l.Provider != "" && !l.UpdatedAt.IsZero() && !l.UpdatedAt.After(l.ReceivedAt) && !l.ReceivedAt.After(at) && at.Sub(l.UpdatedAt) <= 30*time.Minute
}

// WinnerConsensus removes each bookmaker's margin before taking the equal-weight mean.
func WinnerConsensus(lines []WinnerLine, at time.Time, draw bool) (OutcomeProbabilities, int) {
	type quote struct {
		stamp time.Time
		p     OutcomeProbabilities
	}
	books := map[string]quote{}
	for _, l := range lines {
		key := strings.ToLower(strings.TrimSpace(l.Bookmaker))
		if key == "" || !l.eligible(at) {
			continue
		}
		p := l.fair(draw)
		if p == nil {
			continue
		}
		prev, ok := books[key]
		if !ok || prev.stamp.Before(l.UpdatedAt) {
			books[key] = quote{l.UpdatedAt, p}
			continue
		}
		if prev.stamp.Equal(l.UpdatedAt) && !sameOutcomes(p, prev.p) {
			books[key] = quote{stamp: l.UpdatedAt}
		}
	}
	keys := make([]string, 0, len(books))
	for k, q := range books {
		if q.p != nil {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, 0
	}
	sort.Strings(keys)
	result := OutcomeProbabilities{}
	for _, key := range keys {
		for k, p := range books[key].p {
			result[k] += p / float64(len(keys))
		}
	}
	return result, len(keys)
}

func sameOutcomes(a, b OutcomeProbabilities) bool {
	if len(a) != len(b) {
		return false
	}
	for k, p := range a {
		if math.Abs(b[k]-p) > 1e-10 {
			return false
		}
	}
	return true
}

// ShadowBlend preserves the model's conditional score distribution for each outcome.
func ShadowBlend(format competition.SeriesFormat, model map[string]float64, market OutcomeProbabilities, weight float64) map[string]float64 {
	if MapLimit(format) == 0 || !(weight >= 0 && weight <= 1) {
		return nil
	}
	scores := format.PossibleScores()
	if len(model) != len(scores) {
		return nil
	}
	groups := OutcomeProbabilities{}
	sum := 0.0
	for _, s := range scores {
		p := model[s.String()]
		if !(p > 0 && p < 1) {
			return nil
		}
		groups[s.Outcome()] += p
		sum += p
	}
	if math.Abs(sum-1) > 1e-6 || !market.validFor(groups) {
		return nil
	}
	out := map[string]float64{}
	for _, s := range scores {
		k := s.Outcome()
		out[s.String()] = model[s.String()] * (1 - weight + weight*market[k]/groups[k])
	}
	return out
}

func (market OutcomeProbabilities) validFor(groups OutcomeProbabilities) bool {
	if len(groups) != len(market) {
		return false
	}
	sum := 0.0
	for _, k := range outcomeOrder() {
		if _, ok := groups[k]; !ok {
			continue
		}
		if !(market[k] > 0 && market[k] < 1) {
			return false
		}
		sum += market[k]
	}
	return math.Abs(sum-1) <= 1e-6
}
