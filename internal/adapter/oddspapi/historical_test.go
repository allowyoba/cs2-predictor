package oddspapi

import (
	"fmt"
	"strings"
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
			got, err := HistoricalScoreQuote(competition.GameCS2, []byte(raw), "f", "pinnacle", format, cutoff)
			if err != nil || (got != nil) != test.quoted {
				t.Fatalf("quote=%+v, error=%v", got, err)
			}
			if got != nil && (len(got.Prices) != 4 || got.Prices["2:0"] != 270 || !got.ObservedAt.Equal(cutoff.Add(-10*time.Minute))) {
				t.Fatalf("wrong price or freshness: %+v", got)
			}
		})
	}
}

func TestArchiveSelectionConflict(t *testing.T) {
	now := time.Now()
	a := historicalSelection{ID: 1, Active: true, CreatedAt: now, Price: 2}
	b := a
	b.Price = 3
	for _, pair := range [][]historicalSelection{{a, b}, {b, a}, {b, a, b}} {
		if historicalAt(pair, now).Active {
			t.Fatal("ambiguous selection")
		}
		newer := a
		newer.ID++
		if historicalAt(append(pair, newer), now) != newer {
			t.Fatal("later revision ignored")
		}
	}
}

func TestHistoricalSeriesMarketsByDiscipline(t *testing.T) {
	cutoff := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, game := range []competition.GameCode{competition.GameCS2, competition.GameDota2} {
		prefix, bo2 := 17, 178077
		if game == competition.GameDota2 {
			prefix, bo2 = 16, 167601
		}
		for _, tc := range []struct {
			size, market int
			offsets      []int
			scores       []string
		}{
			{1, prefix*10 + 1, []int{0, 1}, []string{"1:0", "0:1"}},
			{2, bo2, []int{0, 1, 2}, []string{"2:0", "1:1", "0:2"}},
			{3, prefix*100 + 57, []int{0, 1, 5, 6}, []string{"2:0", "2:1", "0:2", "1:2"}},
			{5, prefix*100 + 57, []int{2, 3, 4, 7, 8, 9}, []string{"3:0", "3:1", "3:2", "0:3", "1:3", "2:3"}},
		} {
			format := competition.SeriesFormat{Kind: competition.BestOf, Size: tc.size}
			if tc.size == 2 {
				format.Kind = competition.FixedMaps
			}
			var entries []string
			for i, offset := range tc.offsets {
				entries = append(entries, fmt.Sprintf(`"%d":{"players":{"0":[{"id":1,"createdAt":"2026-01-01T11:59:00Z","active":true,"price":%d}]}}`, tc.market+offset, i+2))
			}
			raw := fmt.Sprintf(`{"fixtureId":"f","bookmakers":{"book":{"markets":{"%d":{"outcomes":{%s}}}}}}`, tc.market, strings.Join(entries, ","))
			got, err := HistoricalScoreQuote(game, []byte(raw), "f", "book", format, cutoff)
			if err != nil || got == nil || len(got.Prices) != len(tc.scores) {
				t.Fatalf("%s BO%d incomplete: %v", game, tc.size, err)
			}
			for i, key := range tc.scores {
				if got.Prices[key] != (i+2)*100 {
					t.Fatalf("%s BO%d orientation %s", game, tc.size, key)
				}
			}
		}
	}
}
