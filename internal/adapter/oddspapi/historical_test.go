package oddspapi

import (
	"fmt"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
)

func TestHistoricalScoreQuoteReplaysTheLatestStateOfEachRequiredOutcome(t *testing.T) {
	cutoff := time.Date(2026, 7, 1, 11, 45, 0, 0, time.UTC)
	format := competition.SeriesFormat{Kind: competition.BestOf, Size: 3}
	entry := func(id int, offset time.Duration, active bool, price float64) string {
		return fmt.Sprintf(`{"id":%d,"createdAt":"%s","active":%t,"price":%.2f}`,
			id, cutoff.Add(offset).Format(time.RFC3339), active, price)
	}
	for _, test := range []struct {
		name   string
		state  string
		quoted bool
	}{
		{"active at cutoff", entry(2, 0, true, 2.70), true},
		{"suspended at cutoff", entry(2, 0, false, 2.70), false},
		{"reactivation after cutoff", entry(2, -time.Minute, false, 2.70) + "," + entry(3, time.Minute, true, 4.00), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"fixtureId":"f","bookmakers":{"pinnacle":{"markets":{"1757":{"outcomes":{
"1757":{"players":{"0":[%s,%s]}},
"1758":{"players":{"0":[%s]}},
"1762":{"players":{"0":[%s]}},
"1763":{"players":{"0":[%s]}}
}}}}}}`, test.state, entry(1, -2*time.Minute, true, 2.10), entry(4, -10*time.Minute, true, 3),
				entry(5, -5*time.Minute, true, 4), entry(6, -7*time.Minute, true, 5))
			got, err := HistoricalCS2ScoreQuote([]byte(raw), "f", "pinnacle", format, cutoff)
			if err != nil || (got != nil) != test.quoted {
				t.Fatalf("quote=%+v, error=%v", got, err)
			}
			if got != nil && (len(got.Prices) != 4 || got.Prices["2:0"] != 270 || !got.ObservedAt.Equal(cutoff.Add(-10*time.Minute))) {
				t.Fatalf("wrong price or freshness: %+v", got)
			}
		})
	}
}
