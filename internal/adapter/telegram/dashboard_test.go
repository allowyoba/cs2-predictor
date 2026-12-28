package telegram

import (
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"strings"
	"testing"
)

func TestDashboardTopFiveAndPrivatePosition(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	h := UpdateHandler{Texts: texts}
	board := []scoring.UserStanding{}
	for i, name := range []string{"First", "Second", "Third", "Fourth", "Fifth", "Sixth", "Seventh"} {
		board = append(board, scoring.UserStanding{Rank: i + 1, UserID: common.UserID{Value: int64(i + 1)}, DisplayName: name, Predictions: 1})
	}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		for _, odds := range []bool{false, true} {
			for _, viewer := range []int64{0, 3, 7} {
				body := h.dashboardBoard(chat.Settings{Title: "A & B", Locale: locale}, board, common.UserID{Value: viewer}, odds)
				if !strings.Contains(body, "A &amp; B") || strings.Count(body, "Third") != 1 || !strings.Contains(body, "Fifth") || strings.Contains(body, "Sixth") || strings.Contains(body, "Seventh") != (viewer == 7) {
					t.Fatal("incorrect top five or viewer position")
				}
			}
		}
	}
}
