package oddsmodel

import (
	"testing"
	"time"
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
