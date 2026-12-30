package election

import (
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"reflect"
	"testing"
)

func TestRankingEligibilityAndWeightedAspects(t *testing.T) {
	rows := []scoring.UserStanding{
		{UserID: common.UserID{Value: 1}, Points: 100, Predictions: 100, CorrectPredictions: 90, ExactPredictions: 50, Tournaments: 4, GoldMedals: 3},
		{UserID: common.UserID{Value: 2}, Points: 80, Predictions: 100, CorrectPredictions: 70, ExactPredictions: 30, Tournaments: 4, GoldMedals: 2},
		{UserID: common.UserID{Value: 3}, Points: 60, Predictions: 100, CorrectPredictions: 50, ExactPredictions: 10, Tournaments: 4, GoldMedals: 1},
		{UserID: common.UserID{Value: 4}, Points: 1000, Predictions: 49, CorrectPredictions: 49, ExactPredictions: 49, Tournaments: 4},
		{UserID: common.UserID{Value: 5}, Points: 1000, Predictions: 100, CorrectPredictions: 99, ExactPredictions: 99, Tournaments: 2},
	}
	got := Ranking(rows, -1, 2026)
	if len(got) != 3 || got[0].UserID != 1 || got[0].Score != 100 || got[1].Score != 50 || got[2].Score != 0 {
		t.Fatalf("ranking: %+v", got)
	}
}
func TestRankingTiesIndependentOfInputOrder(t *testing.T) {
	rows := []scoring.UserStanding{}
	for i := int64(1); i <= 4; i++ {
		rows = append(rows, scoring.UserStanding{UserID: common.UserID{Value: i}, Points: 10, Predictions: 50, CorrectPredictions: 25, ExactPredictions: 10, Tournaments: 3})
	}
	a := Ranking(rows, -1, 2026)
	rows[0], rows[3] = rows[3], rows[0]
	b := Ranking(rows, -1, 2026)
	if !reflect.DeepEqual(a, b) || a[0].Score != 50 {
		t.Fatalf("unstable ties: %+v %+v", a, b)
	}
}
func TestLeadersNoVotesAndRunoff(t *testing.T) {
	b := Ballot{Candidates: []Candidate{{UserID: 1}, {UserID: 2}, {UserID: 3}}, Counts: []int{0, 0, 0}}
	if len(Leaders(b)) != 0 {
		t.Fatal("no votes must not produce a winner")
	}
	b.Counts = []int{2, 5, 5}
	if got := Leaders(b); len(got) != 2 || got[0].UserID != 2 || got[1].UserID != 3 {
		t.Fatal(got)
	}
	b.Counts = []int{2, 6, 5}
	if got := Leaders(b); len(got) != 1 || got[0].UserID != 2 {
		t.Fatal(got)
	}
}
func TestDefaultOnAndExplicitOff(t *testing.T) {
	if !common.ChatNotificationEnabled(nil, common.ChatPlayerYear) {
		t.Fatal("default must be on")
	}
	if common.ChatNotificationEnabled(map[string]bool{Kind: false}, common.ChatPlayerYear) {
		t.Fatal("explicit off must win")
	}
}
