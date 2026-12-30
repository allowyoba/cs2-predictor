package scoring

import (
	"cybersport-predictor/internal/platform/common"
	"testing"
)

func TestStandingOrdersDoNotChangeScoringRanks(t *testing.T) {
	rows := []UserStanding{
		{UserID: common.UserID{Value: 1}, Rank: 1, Points: 100, Predictions: 100, CorrectPredictions: 50},
		{UserID: common.UserID{Value: 2}, Rank: 2, Points: 80, Predictions: 10, CorrectPredictions: 9, GoldMedals: 1},
		{UserID: common.UserID{Value: 3}, Rank: 3, Points: 60, Predictions: 200, CorrectPredictions: 100, SilverMedals: 2},
	}
	for _, tc := range []struct {
		order  StandingOrder
		winner int64
	}{{OrderPoints, 1}, {OrderAccuracy, 2}, {OrderMedals, 3}, {OrderPredictions, 3}} {
		got := OrderStandings(rows, tc.order)
		if got[0].UserID.Value != tc.winner || got[0].Rank != 1 {
			t.Fatalf("%s: %+v", tc.order, got)
		}
	}
	if rows[0].UserID.Value != 1 || rows[1].Rank != 2 || rows[2].Rank != 3 {
		t.Fatal("original standings mutated")
	}
	accurate := OrderStandings(rows, OrderAccuracy)
	if accurate[1].Rank != 2 || accurate[2].Rank != 2 {
		t.Fatal("equal accuracy should share rank")
	}
}
func TestAccuracyUsesExactRatiosAndHandlesEmptySample(t *testing.T) {
	rows := []UserStanding{
		{UserID: common.UserID{Value: 1}, Points: 1000},
		{UserID: common.UserID{Value: 2}, Points: 100, Predictions: 1000, CorrectPredictions: 501},
		{UserID: common.UserID{Value: 3}, Points: 1, Predictions: 1000, CorrectPredictions: 502},
	}
	got := OrderStandings(rows, OrderAccuracy)
	if got[0].UserID.Value != 3 || got[1].UserID.Value != 2 || got[2].UserID.Value != 1 {
		t.Fatalf("rounded or empty accuracy: %+v", got)
	}
}
