package app

import (
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestClosedDigestPeriods(t *testing.T) {
	settings := chat.Settings{Timezone: "Europe/Moscow"}
	local := chat.ZoneOrDefault(settings.Timezone)
	for _, tc := range []struct {
		at   string
		kind string
		key  string
	}{
		{"2026-09-30 20:00", "", ""},
		{"2026-10-01 19:59", "", ""},
		{"2026-10-01 20:00", "MONTHLY", "2026-09"},
		{"2026-10-07 23:59", "MONTHLY", "2026-09"},
		{"2026-10-08 00:00", "", ""},
		{"2026-12-31 23:59", "", ""},
		{"2027-01-01 20:00", "ANNUAL", "2026"},
		{"2027-01-02 05:00", "ANNUAL", "2026"},
		{"2028-03-01 20:00", "MONTHLY", "2028-02"},
	} {
		now, err := time.ParseInLocation("2006-01-02 15:04", tc.at, local)
		if err != nil {
			t.Fatal(err)
		}
		job, due := closedPeriod(settings, now.UTC())
		if due != (tc.kind != "") || job.Kind != tc.kind || job.Key != tc.key {
			t.Fatalf("incorrect digest at %s", tc.at)
		}
		if due && (!job.Until.Before(now) || job.Until.Day() != 1 || job.Until.Hour() != 0 || job.From.Month() != time.January) {
			t.Fatalf("wrong local bounds at %s", tc.at)
		}
	}
}

func TestBuildAnnualHighlights_UsesMeaningfulSamplesAndDeterministicWinners(t *testing.T) {
	rows := []scoring.UserStanding{
		{UserID: common.UserID{Value: 2}, DisplayName: "Bob", Rank: 1, Points: 100, CorrectPredictions: 14, ExactPredictions: 8, Predictions: 20},
		{UserID: common.UserID{Value: 3}, DisplayName: "Carol", Rank: 2, Points: 90, CorrectPredictions: 18, ExactPredictions: 10, Predictions: 30},
		{UserID: common.UserID{Value: 1}, DisplayName: "Alice", Rank: 3, Points: 70, CorrectPredictions: 15, ExactPredictions: 5, Predictions: 20},
		// 100% from two predictions must not win the sniper nomination.
		{UserID: common.UserID{Value: 4}, DisplayName: "Dave", Rank: 4, Points: 10, CorrectPredictions: 2, ExactPredictions: 2, Predictions: 2},
	}
	specials := scoring.AnnualSpecials{
		ComebackBaselines: []scoring.ComebackBaseline{
			{UserID: common.UserID{Value: 1}, DisplayName: "Alice", Rank: 8},
			{UserID: common.UserID{Value: 2}, DisplayName: "Bob", Rank: 2},
			{UserID: common.UserID{Value: 3}, DisplayName: "Carol", Rank: 7},
		},
		LongestStreak: &scoring.CorrectStreakInsight{UserID: common.UserID{Value: 4}, DisplayName: "Dave", Streak: 7},
		BestTeamSynergy: &scoring.TeamSynergyInsight{
			UserID: common.UserID{Value: 2}, DisplayName: "Bob", TeamName: "Team Spirit", Correct: 6, Predictions: 7,
		},
	}

	h := buildAnnualHighlights(rows, specials)
	if h.Comeback == nil || h.Comeback.DisplayName != "Carol" || h.Comeback.StartRank != 7 || h.Comeback.FinalRank != 2 {
		t.Fatalf("unexpected comeback: %+v", h.Comeback)
	}
	if h.Sniper == nil || h.Sniper.DisplayName != "Alice" || h.Sniper.Accuracy != 75 || h.Sniper.Predictions != 20 {
		t.Fatalf("unexpected sniper: %+v", h.Sniper)
	}
	if h.Expert == nil || h.Expert.DisplayName != "Carol" || h.Expert.Value != 18 {
		t.Fatalf("unexpected expert: %+v", h.Expert)
	}
	if h.Exact == nil || h.Exact.DisplayName != "Carol" || h.Exact.Value != 10 {
		t.Fatalf("unexpected exact-score winner: %+v", h.Exact)
	}
	if h.Streak == nil || h.Streak.DisplayName != "Dave" || h.Streak.Value != 7 {
		t.Fatalf("unexpected streak: %+v", h.Streak)
	}
	if h.TeamSynergy == nil || h.TeamSynergy.DisplayName != "Bob" || h.TeamSynergy.TeamName != "Team Spirit" || h.TeamSynergy.Accuracy != 86 {
		t.Fatalf("unexpected team synergy: %+v", h.TeamSynergy)
	}
}

func TestBuildAnnualHighlights_OmitsComebackWithoutPositiveClimb(t *testing.T) {
	rows := []scoring.UserStanding{{UserID: common.UserID{Value: 1}, DisplayName: "Alice", Rank: 3, Predictions: 25}}
	specials := scoring.AnnualSpecials{ComebackBaselines: []scoring.ComebackBaseline{{UserID: common.UserID{Value: 1}, DisplayName: "Alice", Rank: 2}}}
	if got := buildAnnualHighlights(rows, specials); got.Comeback != nil {
		t.Fatalf("expected no comeback for a rank decline, got %+v", got.Comeback)
	}
}
