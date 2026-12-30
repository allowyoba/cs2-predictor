package telegram

import (
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestVirtualParticipantTablesKeepColumnWidthsAndHumanRanks(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	comparison := &common.AIComparison{Delta: 4, Common: 12, Points: 8, Exact: 2, Correct: 4, Predictions: 9}
	standings := []scoring.UserStanding{{UserID: common.UserID{Value: 3}, DisplayName: "Human", Rank: 1, Points: 12, AI: comparison}}
	for _, order := range []scoring.StandingOrder{scoring.OrderPoints, scoring.OrderAccuracy, scoring.OrderMedals, scoring.OrderPredictions} {
		table := sortedLeaderboardTable(texts, common.LocaleRU, standings, common.UserID{Value: 3}, order).(map[string]any)
		cells := table["cells"].([][]map[string]any)
		if len(cells) != 3 {
			t.Fatalf("missing virtual row: %+v", cells)
		}
		for _, row := range cells {
			if len(row) != len(cells[0]) {
				t.Fatalf("misaligned columns for %s", order)
			}
		}
		if cells[1][0]["text"] != "1" || cells[2][0]["text"] != "—" || cells[1][len(cells[1])-1]["text"] != "+4 · 12" {
			t.Fatalf("invalid human/virtual ranks: %+v", cells)
		}
	}
	table := notificationTable(texts, common.LocaleRU, nil, comparison).(map[string]any)
	if cells := table["cells"].([][]map[string]any); len(cells) != 2 || len(cells[0]) != 4 {
		t.Fatal("AI-only result lost benchmark")
	}
	if aiDifference(nil) != "—" || aiDifference(&common.AIComparison{}) != "—" {
		t.Fatal("no common matches shown as zero")
	}
}

func TestResultAIExplanationIsHidden(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	p := &MatchResultPublisher{texts: texts}
	title, blocks := p.addAIForecast(common.LocaleRU, &common.AIForecast{Score: "2:1", Reason: "<form>", Model: "model"}, "Result", nil)
	if !strings.HasPrefix(title, "Result\n\n<tg-spoiler>") || !strings.HasSuffix(title, "&lt;form&gt;</tg-spoiler>") ||
		len(blocks) != 1 || blocks[0].(map[string]any)["type"] != "details" {
		t.Fatal("analysis must be hidden and escaped")
	}
	if title, blocks = p.addAIForecast(common.LocaleEN, nil, "Result", nil); title != "Result" || len(blocks) != 0 {
		t.Fatal("unexpected analysis without an AI prediction")
	}
}
