package oddsmodel

import (
	"cybersport-predictor/internal/domain/competition"
	"math"
	"testing"
	"time"
)

func TestWinnerConsensus(t *testing.T) {
	now := time.Now().UTC()
	a := WinnerLine{Provider: "a", Bookmaker: "Book", EventID: "fixture", Market: "h2h", UpdatedAt: now.Add(-time.Minute), ReceivedAt: now, First: 1.5, Second: 2.5}
	mirror := a
	mirror.Provider = "b"
	mirror.Bookmaker = " book "
	other := a
	other.Bookmaker = "b"
	other.First, other.Second = 2, 2
	stale := a
	stale.Bookmaker = "old"
	stale.UpdatedAt = now.Add(-31 * time.Minute)
	future := a
	future.Bookmaker = "future"
	future.ReceivedAt = now.Add(time.Nanosecond)
	p, n := WinnerConsensus([]WinnerLine{a, mirror, other, stale, future}, now, false)
	if n != 2 || math.Abs(p[competition.OutcomeFirst]-0.5625) > 1e-10 {
		t.Fatal("incorrect fair probability", p, n)
	}
	mirror.Second = 3
	if _, n := WinnerConsensus([]WinnerLine{a, mirror}, now, false); n != 0 {
		t.Fatal("conflicting duplicate accepted")
	}
	if _, n := WinnerConsensus([]WinnerLine{a}, now, true); n != 0 {
		t.Fatal("BO2 missing draw accepted")
	}
}

func TestShadowBlendPreservesConditionals(t *testing.T) {
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	model := map[string]float64{"2:0": 0.2, "2:1": 0.3, "0:2": 0.2, "1:2": 0.3}
	market := OutcomeProbabilities{competition.OutcomeFirst: 0.7, competition.OutcomeSecond: 0.3}
	for _, w := range []float64{0.25, 0.5} {
		result := ShadowBlend(format, model, market, w)
		if math.Abs(result["2:0"]-(0.5+0.2*w)*0.4) > 1e-9 || math.Abs(result["1:2"]-(0.5-0.2*w)*0.6) > 1e-9 {
			t.Fatal(result)
		}
	}
	bo2, _ := competition.NewSeriesFormat(competition.FixedMaps, 2)
	model = map[string]float64{"2:0": 0.3, "1:1": 0.4, "0:2": 0.3}
	if ShadowBlend(bo2, model, market, 0.25) != nil {
		t.Fatal("two-way market applied to BO2")
	}
	market[competition.OutcomeFirst] = 0.5
	market[competition.OutcomeDraw] = 0.2
	if got := ShadowBlend(bo2, model, market, 0.5); math.Abs(got["1:1"]-0.3) > 1e-9 {
		t.Fatal(got)
	}
}
