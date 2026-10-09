package telegram

import (
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/domain/subscription"
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestFollowExpertRequiresSampleAndComparesAccuracy(t *testing.T) {
	standings := []scoring.UserStanding{{DisplayName: "Tiny", Predictions: 9, CorrectPredictions: 9, Points: 100}, {DisplayName: "Good", Predictions: 10, CorrectPredictions: 8, Points: 20}, {DisplayName: "Tie", Predictions: 20, CorrectPredictions: 16, Points: 25}, {DisplayName: "Lower", Predictions: 30, CorrectPredictions: 23, Points: 100}}
	expert := followExpert(standings)
	if expert == nil || expert.DisplayName != "Tie" {
		t.Fatalf("expert: %+v", expert)
	}
	if followExpert(standings[:1]) != nil {
		t.Fatal("insufficient sample accepted")
	}
}
func TestFollowCallbackFitsManagedChat(t *testing.T) {
	data := followYearData(subscription.TargetPlayer, uuid.NewString(), 2026, 100)
	if len(data+"@"+strings.Repeat("x", 13)) > 64 {
		t.Fatalf("oversized callback: %s", data)
	}
}
