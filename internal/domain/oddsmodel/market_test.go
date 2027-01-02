package oddsmodel

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
)

func TestFreshMarketRequiresQuoteInLastHourAndBeforeCutoff(t *testing.T) {
	start := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		observed time.Time
		fresh    bool
	}{
		{time.Time{}, false},
		{start.Add(-time.Hour - time.Second), false},
		{start.Add(-time.Hour), true},
		{start.Add(-30 * time.Minute), true},
		{start.Add(-PrematchHorizon), true},
		{start.Add(-PrematchHorizon + time.Second), false},
	} {
		match := Match{StartedAt: start, MarketObservedAt: c.observed}
		if got := match.hasFreshMarket(); got != c.fresh {
			t.Errorf("observed %v: fresh=%v, want %v", c.observed, got, c.fresh)
		}
	}
}

func TestPairedAuditAndTrainingRejectInvalidBoards(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	draw := Match{
		StartedAt: start, AvailableAt: start.Add(time.Hour),
		Format:           competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2},
		Final:            competition.MatchScore{First: 1, Second: 1},
		MarketObservedAt: start.Add(-PrematchHorizon),
		MarketPrices:     map[string]int{"2:0": 200, "1:1": 300, "0:2": 300},
	}
	old, late, unknown, incomplete, invalid, single := draw, draw, draw, draw, draw, draw
	old.MarketObservedAt = start.Add(-2 * time.Hour)
	old.Final = competition.MatchScore{First: 2}
	late.MarketObservedAt = draw.MarketObservedAt.Add(time.Nanosecond)
	unknown.MarketObservedAt = time.Time{}
	incomplete.MarketPrices = map[string]int{"2:0": 200, "0:2": 200}
	invalid.MarketPrices = map[string]int{"2:0": 200, "1:1": 100, "0:2": 300}
	single.Format = competition.SeriesFormat{Kind: competition.BestOf, Size: 1}
	single.Final = competition.MatchScore{First: 1}
	single.MarketPrices = map[string]int{"1:0": 200, "0:1": 200}
	rows := []Match{draw, old, late, unknown, incomplete, invalid, single}
	report := Evaluate(rows, start, 0)
	bo2 := report.ByFormat["BO2"]
	if report.Market.Matched != 3 || report.FreshMarket.Matched != 2 || bo2.Eligible != 6 || bo2.Predicted != 6 || bo2.Market.Matched != 2 || bo2.FreshMarket.Matched != 1 || report.ByFormat["BO1"].Market.Matched != 1 {
		t.Fatal("paired coverage", report)
	}
	checkMetric := func(got *float64, want float64) {
		t.Helper()
		if got == nil || math.Abs(*got-want) > 1e-10 {
			t.Fatalf("metric %v, want %v", got, want)
		}
	}
	// Removing the margin gives 3/7, 2/7 and 2/7.
	checkMetric(bo2.FreshMarket.MarketBrier, 38.0/49)
	checkMetric(bo2.FreshMarket.MarketLogLoss, math.Log(3.5))
	checkMetric(bo2.Market.MarketBrier, 31.0/49)
	checkMetric(bo2.FreshMarket.ModelBrier, *Evaluate([]Match{draw}, start, 0).OutcomeBrier)
	checkMetric(report.Market.MarketBrier, (62.0/49+0.5)/3)
	empty := Evaluate(rows, start, 1).ByFormat["BO2"]
	if empty.Eligible != 6 || empty.Predicted != 0 || empty.Market.ModelBrier != nil || empty.Market.MarketBrier != nil {
		t.Fatal("no prediction should yield null paired metrics")
	}
	var stream bytes.Buffer
	if err := ExportTraining(&stream, rows, start); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&stream)
	for i := range rows {
		var row trainingExample
		if err := decoder.Decode(&row); err != nil || (row.MarketPrices != nil) != (i < 2 || i == 6) || row.FreshMarket != (i == 0 || i == 6) {
			t.Fatalf("wrong exported board at %d: %v", i, err)
		}
	}
}
