package oddsmodel

import (
	"math"
	"testing"

	"cybersport-predictor/internal/domain/competition"
)

func TestSeriesUsesMapOrderAndStopsAtWinningScore(t *testing.T) {
	format := competition.SeriesFormat{Kind: competition.BestOf, Size: 3}
	got, err := Series(format, []float64{0.7, 0.6, 0.4})
	if err != nil {
		t.Fatal(err)
	}
	want := map[competition.MatchScore]float64{
		{First: 2, Second: 0}: .42,
		{First: 2, Second: 1}: .184,
		{First: 1, Second: 2}: .276,
		{First: 0, Second: 2}: .12,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d scores, want %d", len(got), len(want))
	}
	for score, probability := range want {
		if math.Abs(got[score]-probability) > 1e-9 {
			t.Errorf("%v: got %.8f, want %.8f", score, got[score], probability)
		}
	}
}

func TestFixedMapSeriesIncludesDraw(t *testing.T) {
	format := competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2}
	got, err := Series(format, []float64{.5, .5})
	if err != nil {
		t.Fatal(err)
	}
	if got[competition.MatchScore{First: 1, Second: 1}] != .5 || len(got) != 3 {
		t.Fatalf("unexpected fixed-map distribution: %v", got)
	}
}
