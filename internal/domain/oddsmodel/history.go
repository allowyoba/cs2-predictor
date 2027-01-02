package oddsmodel

import (
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

const Version = "map-rating-v2"

const PrematchHorizon = 15 * time.Minute
const MinTeamMaps = 10

func TrainingCutoff(at time.Time) time.Time {
	return at.UTC().Truncate(time.Hour)
}

func TrainingStart(cutoff time.Time) time.Time {
	return cutoff.UTC().AddDate(-1, 0, 0)
}

type Map struct {
	Name        string
	Winner      competition.Outcome
	AvailableAt time.Time
}

type Match struct {
	ID                     common.MatchID
	First, Second          common.TeamID
	StartedAt, AvailableAt time.Time
	Format                 competition.SeriesFormat
	Final                  competition.MatchScore
	Maps                   []Map
	MarketPrices           map[string]int
	MarketObservedAt       time.Time
}

// Snapshot records the exact probabilities used to render a poll.
type Snapshot struct {
	Version       string             `json:"version"`
	TrainedBefore time.Time          `json:"trained_before"`
	Probabilities map[string]float64 `json:"probabilities"`
}

type rating struct {
	strength float64
	maps     int
}

type model struct {
	teams  map[common.TeamID]rating
	recent map[common.TeamID]rating
	byMap  map[string]map[common.TeamID]rating
}

// Ratings is an immutable set of strengths built from maps available at its cutoff.
type Ratings struct{ model model }

func Train(history []Match, cutoff time.Time) Ratings {
	sorted := append([]Match(nil), history...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].AvailableAt.Before(sorted[j].AvailableAt) })
	return Ratings{model: trainSorted(sorted, cutoff)}
}

func trainSorted(history []Match, cutoff time.Time) model {
	from := TrainingStart(cutoff)
	recentFrom := cutoff.AddDate(0, 0, -90)
	m := model{teams: make(map[common.TeamID]rating), recent: make(map[common.TeamID]rating), byMap: make(map[string]map[common.TeamID]rating)}
	for _, result := range history {
		if !result.AvailableAt.Before(cutoff) {
			break
		}
		if !result.StartedAt.Before(from) && result.AvailableAt.After(result.StartedAt) && validResult(result) {
			m.learn(result, cutoff)
			if !result.StartedAt.Before(recentFrom) {
				updateSeries(m.recent, result.First, result.Second, result.Final)
			}
		}
	}
	return m
}

func (r Ratings) Estimate(first, second common.TeamID, format competition.SeriesFormat, minMaps int) map[competition.MatchScore]float64 {
	if r.model.teams[first].maps < minMaps || r.model.teams[second].maps < minMaps {
		return nil
	}
	return r.model.prematch(Match{First: first, Second: second, Format: format})
}

type Evaluation struct {
	ByFormat                 map[string]FormatComparison `json:"by_format"`
	Version                  string                      `json:"version"`
	Eligible                 int                         `json:"eligible"`
	Predicted                int                         `json:"predicted"`
	ExactScoreLogLoss        *float64                    `json:"exact_score_log_loss"`
	UniformExactScoreLogLoss *float64                    `json:"uniform_exact_score_log_loss"`
	Market                   MarketEvaluation            `json:"market_comparison"`
	FreshMarket              MarketEvaluation            `json:"fresh_market_comparison"`
	OutcomeBrier             *float64                    `json:"outcome_brier"`
}

// Evaluate replays the prematch forecast with a strict cutoff on when results were available.
func Evaluate(history []Match, since time.Time, minMaps int) Evaluation {
	out := Evaluation{Version: Version}
	var loss, uniformLoss, outcomeBrier float64
	var totals comparisonTotals
	formats := make(map[string]*comparisonTotals)
	replayPrematch(history, since, func(match Match, m model) {
		out.Eligible++
		label := match.Format.Label()
		group := formats[label]
		if group == nil {
			group = &comparisonTotals{}
			formats[label] = group
		}
		group.eligible++
		if m.teams[match.First].maps < minMaps || m.teams[match.Second].maps < minMaps {
			return
		}
		distribution := m.prematch(match)
		observed := distribution[match.Final]
		if observed <= 0 {
			return
		}
		options := match.Format.PossibleScores()
		scoreLoss, outcomeLoss := forecastLoss(options, distribution, match.Final)
		loss += scoreLoss
		uniformLoss += math.Log(float64(len(distribution)))
		outcomeBrier += outcomeLoss
		pair := pairedScores(match, options, scoreLoss, outcomeLoss)
		fresh := match.hasFreshMarket()
		totals.observe(pair, fresh)
		group.observe(pair, fresh)
	})
	out.Predicted = totals.predicted
	out.ByFormat = make(map[string]FormatComparison, len(formats))
	for label, group := range formats {
		out.ByFormat[label] = FormatComparison{Eligible: group.eligible, Predicted: group.predicted, Market: group.all.result(), FreshMarket: group.fresh.result()}
	}
	if out.Predicted > 0 {
		count := float64(out.Predicted)
		exact, uniform, outcome := loss/count, uniformLoss/count, outcomeBrier/count
		out.ExactScoreLogLoss, out.UniformExactScoreLogLoss, out.OutcomeBrier = &exact, &uniform, &outcome
	}
	out.Market = totals.all.result()
	out.FreshMarket = totals.fresh.result()
	return out
}

func prematchTime(m Match) time.Time { return m.StartedAt.Add(-PrematchHorizon) }

func replayPrematch(history []Match, since time.Time, visit func(Match, model)) {
	replayAt(history, since, prematchTime, func(m Match, rating model, _ time.Time) {
		visit(m, rating)
	})
}

func replayAt(history []Match, since time.Time, forecast func(Match) time.Time, visit func(Match, model, time.Time)) {
	byStart := append([]Match(nil), history...)
	byAvailability := append([]Match(nil), history...)
	sort.SliceStable(byStart, func(i, j int) bool { return byStart[i].StartedAt.Before(byStart[j].StartedAt) })
	sort.SliceStable(byAvailability, func(i, j int) bool { return byAvailability[i].AvailableAt.Before(byAvailability[j].AvailableAt) })
	var previousCutoff time.Time
	var rating model
	for _, match := range byStart {
		if match.StartedAt.Before(since) || !match.AvailableAt.After(match.StartedAt) || !validResult(match) {
			continue
		}
		at := forecast(match)
		if at.IsZero() || !at.Before(match.StartedAt) {
			continue
		}
		cutoff := TrainingCutoff(at)
		if !cutoff.Equal(previousCutoff) {
			rating = trainSorted(byAvailability, cutoff)
			previousCutoff = cutoff
		}
		visit(match, rating, at)
	}
}

func validResult(match Match) bool {
	return MapLimit(match.Format) != 0 && match.Format.IsFinalScore(match.Final)
}

func (m model) learn(match Match, cutoff time.Time) {
	for _, result := range match.Maps {
		if !result.AvailableAt.Before(cutoff) || (result.Winner != competition.OutcomeFirst && result.Winner != competition.OutcomeSecond) {
			continue
		}
		actual := 0.0
		if result.Winner == competition.OutcomeFirst {
			actual = 1
		}

		key := strings.ToLower(strings.TrimSpace(result.Name))
		if key == "" {
			continue
		}
		if m.byMap[key] == nil {
			m.byMap[key] = make(map[common.TeamID]rating)
		}
		update(m.byMap[key], match.First, match.Second, actual)
	}
	// Exact final scores identify the total wins even when individual maps are absent.
	updateSeries(m.teams, match.First, match.Second, match.Final)
}

func updateSeries(ratings map[common.TeamID]rating, first, second common.TeamID, score competition.MatchScore) {
	n := score.First + score.Second
	if n <= 0 {
		return
	}
	a, b := ratings[first], ratings[second]
	actual := float64(score.First) / float64(n)
	delta := 0.12 * float64(n) * (actual - logistic(a.strength-b.strength))
	ratings[first] = rating{strength: a.strength + delta, maps: a.maps + n}
	ratings[second] = rating{strength: b.strength - delta, maps: b.maps + n}
}

func update(ratings map[common.TeamID]rating, first, second common.TeamID, outcome float64) {
	a, b := ratings[first], ratings[second]
	delta := 0.12 * (outcome - logistic(a.strength-b.strength))
	ratings[first] = rating{strength: a.strength + delta, maps: a.maps + 1}
	ratings[second] = rating{strength: b.strength - delta, maps: b.maps + 1}
}

func (m model) prematch(match Match) map[competition.MatchScore]float64 {
	return scoreDistribution(match.Format, m.mapProbability(match))
}

func scoreDistribution(format competition.SeriesFormat, p float64) map[competition.MatchScore]float64 {
	n := MapLimit(format)
	if n == 0 {
		return nil
	}
	maps := make([]float64, n)
	for i := range maps {
		maps[i] = p
	}
	distribution, _ := Series(format, maps)
	return distribution
}

func (m model) mapProbability(match Match) float64 {
	base := m.teams[match.First].strength - m.teams[match.Second].strength
	// Without contemporaneous veto records, average shared-map strengths by historical sample.
	var weighted, weight float64
	for _, name := range slices.Sorted(maps.Keys(m.byMap)) {
		ratings := m.byMap[name]
		a, b := ratings[match.First], ratings[match.Second]
		sample := float64(min(a.maps, b.maps))
		weighted += sample * logistic(a.strength-b.strength)
		weight += sample
	}
	p := (20*logistic(base) + weighted) / (20 + weight)
	return max(0.0001, min(0.9999, p))
}

func logistic(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

func brier(options []competition.MatchScore, distribution map[competition.MatchScore]float64, actual competition.Outcome) float64 {
	// Keep floating-point sums independent of Go map iteration order.
	outcomes := OutcomeProbabilities{}
	for _, score := range options {
		outcomes[score.Outcome()] += distribution[score]
	}
	var sum float64
	for _, outcome := range outcomeOrder() {
		diff := outcomes[outcome]
		if outcome == actual {
			diff--
		}
		sum += diff * diff
	}
	return sum
}
