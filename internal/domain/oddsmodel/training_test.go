package oddsmodel

import (
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestReplayMatchesRuntimeTrainingCutoff(t *testing.T) {
	first, second := common.NewTeamID(), common.NewTeamID()
	start := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	cutoff := TrainingCutoff(start.Add(-PrematchHorizon))
	format := competition.SeriesFormat{Kind: competition.BestOf, Size: 3}
	match := func(played, available time.Time, firstWins, secondWins int) Match {
		return Match{First: first, Second: second, StartedAt: played, AvailableAt: available,
			Format: format, Final: competition.MatchScore{First: firstWins, Second: secondWins}}
	}
	fresh := match(cutoff.Add(-4*time.Hour), cutoff.Add(-time.Hour), 2, 0)
	fresh.Maps = []Map{{Name: "Nuke", Winner: competition.OutcomeSecond, AvailableAt: cutoff.Add(time.Minute)}}
	older := match(cutoff.AddDate(0, 0, -100), cutoff.AddDate(0, 0, -100).Add(time.Hour), 0, 2)
	target := match(start, start.Add(time.Hour), 2, 1)
	history := []Match{
		match(TrainingStart(cutoff).Add(-time.Second), TrainingStart(cutoff).Add(time.Hour), 0, 2),
		fresh, older,
		match(cutoff.Add(-time.Hour), cutoff.Add(time.Minute), 0, 2),
		match(cutoff.Add(-time.Hour), cutoff, 0, 2),
		target,
	}
	expected := Train([]Match{fresh, older}, cutoff).Estimate(first, second, format, 1)[target.Final]
	if expected <= 0 {
		t.Fatal("fixture lacks a usable baseline")
	}
	seen := 0
	replayPrematch(history, start, func(observed Match, rating model) {
		seen++
		if len(rating.byMap) != 0 {
			t.Fatal("map result observed after cutoff entered the rating")
		}
		if rating.recent[first].maps != 2 || rating.recent[first].strength <= 0 {
			t.Fatalf("recent rating included an old or unavailable result: %+v", rating.recent[first])
		}
		if got := rating.prematch(observed)[target.Final]; got != expected {
			t.Fatalf("backtest and live model disagree: %v vs %v", got, expected)
		}
	})
	if seen != 1 {
		t.Fatalf("replay saw %d targets, want 1", seen)
	}
}
