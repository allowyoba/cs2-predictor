package telegram

import (
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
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
	scope := chatScope(common.ChatID{Value: -1 << 63}).prefix()
	for _, source := range []string{"g", "i", "v"} {
		b := followBoard{followSelection: followSelection{kind: subscription.TargetPlayer, id: uuid.New(), browse: source == "v"}, managed: source != "g"}
		if b.managed {
			b.page = 1<<20 - 1
		}
		for _, year := range []int{2026, 2025} {
			data := b.data(year, 1<<20-1)
			got, y, page, err := parseFollowBoard(data)
			if err != nil || got != b || y != year || page != 1<<20-1 || len(scope+data) > 64 || len(scope+got.back()) > 64 {
				t.Fatalf("invalid board %s: %v", source, err)
			}
			if source == "g" && got.back() != "rank:follows" || source != "g" && got.back() != b.route(source) {
				t.Fatal("wrong origin")
			}
		}
	}
}

func TestFollowBoardRejectsInvalidOriginsAndLostAccess(t *testing.T) {
	b := followBoard{followSelection: followSelection{kind: subscription.TargetTeam, id: uuid.New()}, managed: true}
	data := b.data(2026, 0)
	for _, suffix := range []string{"", "i", "x1", "vzzzz", "g:extra"} {
		if _, _, _, err := parseFollowBoard(data[:len(data)-2] + suffix); err == nil {
			t.Fatal("invalid origin accepted")
		}
	}
	h := &UpdateHandler{}
	for _, managed := range []bool{true, false} {
		b.managed = managed
		data = b.data(2026, 0)
		if _, err := h.routeFollowYear(t.Context(), dmCallback(data), replyTarget{}, chat.Settings{}, data); err == nil {
			t.Fatal("missing authorization accepted")
		}
	}
}
