package oddsmodel

import (
	"math"
	"testing"

	"cs2predictor/internal/domain/competition"
)

func TestSnapshotScoresAndCalibrationInputs(t *testing.T) {
	f := competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2}
	actual := competition.MatchScore{First: 1, Second: 1}
	p := map[string]float64{"2:0": 0.1, "1:1": 0.6, "0:2": 0.3}
	pick, loss := EvaluateSnapshot(f, actual, p)
	if pick == nil || *pick != actual || loss == nil || !loss.TopExact || loss.TopProbability != 0.6 || math.Abs(loss.LogLoss+math.Log(0.6)) > 1e-10 || math.Abs(loss.Brier-0.26) > 1e-10 {
		t.Fatal("incorrect draw probability metrics")
	}
	p["1:1"], p["0:2"] = 0.45, 0.45
	pick, loss = EvaluateSnapshot(f, actual, p)
	if pick != nil || loss == nil || loss.TopProbability != 0 {
		t.Fatal("tied prediction assigned a score")
	}
	for _, bad := range []float64{0, 0.25, math.NaN(), math.Inf(1)} {
		p["0:2"] = bad
		if pick, loss := EvaluateSnapshot(f, actual, p); pick != nil || loss != nil {
			t.Fatal("invalid distribution accepted")
		}
	}
	prices := map[string]int{"2:0": 150, "1:1": 150, "0:2": 300}
	if QuotedPick(f, prices) != nil {
		t.Fatal("tied prices assigned a score")
	}
	prices["2:0"] = 160
	if guess := QuotedPick(f, prices); guess == nil || *guess != actual {
		t.Fatal("favourite missed")
	}
	delete(prices, "0:2")
	if QuotedPick(f, prices) != nil {
		t.Fatal("incomplete quote")
	}
}
