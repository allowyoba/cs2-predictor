package oddsmodel

import (
	"math"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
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

func TestRepeatableForecastAndMarketMetrics(t *testing.T) {
	for _, f := range []competition.SeriesFormat{
		{Kind: competition.BestOf, Size: 1}, {Kind: competition.FixedMaps, Size: 2},
		{Kind: competition.BestOf, Size: 3}, {Kind: competition.BestOf, Size: 5}, {Kind: competition.FirstTo, Size: 5},
	} {
		scores := f.PossibleScores()
		d := scoreDistribution(f, 0.417)
		p := map[string]float64{}
		match := Match{StartedAt: time.Unix(10000, 0), MarketObservedAt: time.Unix(8000, 0), Format: f, Final: scores[0], MarketPrices: map[string]int{}}
		for i, s := range scores {
			p[s.String()] = d[s]
			match.MarketPrices[s.String()] = 151 + i*67
		}
		_, want := EvaluateSnapshot(f, match.Final, p)
		if want == nil {
			t.Fatal("missing snapshot")
		}
		var initial marketScores
		for i := range 128 {
			_, got := EvaluateSnapshot(f, match.Final, p)
			if got == nil || *got != *want {
				t.Fatalf("%v: snapshot loss changed", f)
			}
			market := pairedScores(match, scores, got.LogLoss, got.Brier)
			if market.matched != 1 || i > 0 && market != initial {
				t.Fatalf("%v: market loss changed", f)
			}
			initial = market
		}
	}
}
