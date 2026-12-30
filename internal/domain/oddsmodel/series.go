// Package oddsmodel estimates prematch probabilities from completed map results.
package oddsmodel

import (
	"fmt"
	"math"

	"cybersport-predictor/internal/domain/competition"
)

// Series gives the distribution of final scores for an ordered set of map probabilities.
func Series(format competition.SeriesFormat, maps []float64) (map[competition.MatchScore]float64, error) {
	limit := MapLimit(format)
	if limit == 0 || len(maps) != limit {
		return nil, fmt.Errorf("invalid format or map probability count")
	}
	active := map[competition.MatchScore]float64{{}: 1}
	final := make(map[competition.MatchScore]float64)
	for played, p := range maps {
		if math.IsNaN(p) || p <= 0 || p >= 1 {
			return nil, fmt.Errorf("map probability must be between zero and one")
		}
		next := make(map[competition.MatchScore]float64)
		for first := 0; first <= played; first++ {
			score := competition.MatchScore{First: first, Second: played - first}
			probability, ok := active[score]
			if !ok {
				continue
			}
			addScore(format, next, final, competition.MatchScore{First: score.First + 1, Second: score.Second}, probability*p)
			addScore(format, next, final, competition.MatchScore{First: score.First, Second: score.Second + 1}, probability*(1-p))
		}
		active = next
	}
	return final, nil
}

func addScore(format competition.SeriesFormat, active, final map[competition.MatchScore]float64, score competition.MatchScore, p float64) {
	finished := score.First+score.Second == format.Size
	if format.Kind != competition.FixedMaps {
		target := format.ExactPoints()
		finished = score.First == target || score.Second == target
	}
	if finished {
		final[score] += p
	} else {
		active[score] += p
	}
}

func MapLimit(format competition.SeriesFormat) int {
	// Bound the work for corrupt or unsupported provider formats.
	if format.Size < 1 || format.Size > 15 {
		return 0
	}
	switch format.Kind {
	case competition.BestOf, competition.FirstTo:
		return 2*format.ExactPoints() - 1
	case competition.FixedMaps:
		return format.Size
	default:
		return 0
	}
}
