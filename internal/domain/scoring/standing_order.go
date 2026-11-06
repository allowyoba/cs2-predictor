package scoring

import (
	"slices"
	"sort"
)

type StandingOrder string

const (
	OrderPoints      StandingOrder = "points"
	OrderAccuracy    StandingOrder = "accuracy"
	OrderMedals      StandingOrder = "medals"
	OrderPredictions StandingOrder = "predictions"
)

// OrderStandings sorts a copy; the scoring leaderboard and awarded medals
// keep their original points-based ranks.
func OrderStandings(rows []UserStanding, order StandingOrder) []UserStanding {
	out := slices.Clone(rows)
	if order == OrderPoints || order == "" {
		return out
	}
	sort.Slice(out, func(i, j int) bool {
		if cmp := standingMetric(out[i], out[j], order); cmp != 0 {
			return cmp > 0
		}
		if out[i].Points != out[j].Points {
			return out[i].Points > out[j].Points
		}
		if out[i].Predictions != out[j].Predictions {
			return out[i].Predictions > out[j].Predictions
		}
		return out[i].UserID.Value < out[j].UserID.Value
	})
	rank := 0
	for i := range out {
		if i == 0 || standingMetric(out[i-1], out[i], order) != 0 {
			rank++
		}
		out[i].Rank = rank
		out[i].PreviousRank = nil
	}
	return out
}
func standingMetric(a, b UserStanding, order StandingOrder) int64 {
	switch order {
	case OrderAccuracy:
		ad, bd := max(a.Predictions, 1), max(b.Predictions, 1)
		return int64(a.CorrectPredictions)*int64(bd) - int64(b.CorrectPredictions)*int64(ad)
	case OrderMedals:
		return int64(a.GoldMedals+a.SilverMedals+a.BronzeMedals) - int64(b.GoldMedals+b.SilverMedals+b.BronzeMedals)
	case OrderPredictions:
		return int64(a.Predictions) - int64(b.Predictions)
	default:
		return int64(a.Points) - int64(b.Points)
	}
}
