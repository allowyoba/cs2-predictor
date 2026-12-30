package oddsmodel

import (
	"math"

	"cybersport-predictor/internal/domain/competition"
)

// ForecastLoss uses the complete score distribution, including tied top scores.
type ForecastLoss struct {
	LogLoss, Brier, TopProbability float64
	TopExact                       bool
}

func forecastLoss(options []competition.MatchScore, distribution map[competition.MatchScore]float64, actual competition.MatchScore) (float64, float64) {
	return -math.Log(distribution[actual]), brier(options, distribution, actual.Outcome())
}

// A tied maximum has no unique score pick. Never break ties using the final result.
func EvaluateSnapshot(format competition.SeriesFormat, actual competition.MatchScore, probabilities map[string]float64) (*competition.MatchScore, *ForecastLoss) {
	if MapLimit(format) == 0 {
		return nil, nil
	}
	options := format.PossibleScores()
	if len(probabilities) != len(options) {
		return nil, nil
	}
	d := make(map[competition.MatchScore]float64, len(options))
	var sum, best float64
	var pick *competition.MatchScore
	for _, s := range options {
		p := probabilities[s.String()]
		if !(p > 0 && p < 1) {
			return nil, nil
		}
		d[s] = p
		sum += p
		switch {
		case p > best:
			best, pick = p, &s
		case p == best:
			pick = nil
		}
	}
	if math.Abs(1-sum) > 1e-8 || d[actual] == 0 {
		return nil, nil
	}
	logLoss, outcomeBrier := forecastLoss(options, d, actual)
	loss := &ForecastLoss{LogLoss: logLoss, Brier: outcomeBrier}
	if pick != nil {
		loss.TopProbability = best
		loss.TopExact = *pick == actual
	}
	return pick, loss
}

// Rounded historical prices establish only an unambiguous favourite.
func QuotedPick(format competition.SeriesFormat, prices map[string]int) *competition.MatchScore {
	if MapLimit(format) == 0 {
		return nil
	}
	options := format.PossibleScores()
	if len(prices) != len(options) {
		return nil
	}
	var pick *competition.MatchScore
	lowest := math.MaxInt
	for _, s := range options {
		v := prices[s.String()]
		if v <= 100 {
			return nil
		}
		switch {
		case v < lowest:
			lowest, pick = v, &s
		case v == lowest:
			pick = nil
		}
	}
	return pick
}
