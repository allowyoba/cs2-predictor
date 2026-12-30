package scoring

import (
	"testing"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
)

func TestCommonCohortNeverUsesExtraPredictions(t *testing.T) {
	var r ComparisonReport
	correct := competition.MatchScore{First: 2}
	wrong := competition.MatchScore{Second: 2}
	s := ForecastSample{Game: competition.GameCS2, Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 3}, Mine: correct, Actual: correct, Majority: competition.OutcomeFirst, AI: &wrong, Model: &correct, Loss: &oddsmodel.ForecastLoss{Brier: 0.2, LogLoss: 0.6, TopProbability: 0.55, TopExact: true}}
	r.Add(s)
	s.Mine = wrong
	s.Majority = ""
	s.AI = &correct
	s.Loss = &oddsmodel.ForecastLoss{Brier: 0.6, LogLoss: 1, TopProbability: 0.4}
	r.Add(s)
	s.Game = competition.GameDota2
	s.Model, s.Loss = nil, nil
	r.Add(s)
	total := r.Total
	if total.Eligible != 3 || total.Shared.Count != 1 || total.Shared.Mine.Exact != 1 || total.Shared.AI.Correct != 0 || total.Shared.MajorityCorrect != 1 || total.Shared.Model.Exact != 1 {
		t.Fatal("shared set mismatch")
	}
	if total.AI.Count != 3 || total.AI.Other.Correct != 2 || total.Model.Count != 2 || total.Majority.Count != 1 || total.Model.Mine.Correct != 1 {
		t.Fatal("pairwise sets incorrect")
	}
	if len(r.Groups) != 2 || r.Groups[0].Eligible != 2 || r.Groups[1].Quality != nil || total.Quality.Count != 2 || total.Quality.Brier != 0.4 || total.Quality.LogLoss != 0.8 || len(total.Quality.Bins) != 1 || total.Quality.Bins[0].Hits != 1 {
		t.Fatal("calibration or segment mismatch")
	}
}
