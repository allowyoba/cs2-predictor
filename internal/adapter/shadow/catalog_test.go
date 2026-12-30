package shadow

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/platform/quota"
)

type fakeBudget struct {
	deny            bool
	calls, finished int
	until           time.Time
}

func (f *fakeBudget) ReserveShadow(context.Context, quota.Request) (int64, error) {
	if f.deny {
		return 0, nil
	}
	f.calls++
	return 1, nil
}
func (f *fakeBudget) FinishShadow(context.Context, string, int64, int64) error {
	f.finished++
	return nil
}
func (f *fakeBudget) DeferProvider(_ context.Context, _ string, until time.Time) error {
	f.until = until
	return nil
}

type roundTrip func(*http.Request) (*http.Response, error)

func (rt roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }
func TestCatalogGuards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		deny   bool
		key    string
		want   int
	}{
		{"disabled", 200, false, "", 0}, {"empty budget", 200, true, "test", 0}, {"invalid key", 401, false, "test", 1}, {"rate limit", 429, false, "test", 1}, {"timeout", 0, false, "test", 1}, {"redirect", 302, false, "test", 1}, {"available", 200, false, "test", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeBudget{deny: tc.deny}
			calls := 0
			c := Catalog{Source: "MOVIODDS", Key: tc.key, Client: Client{Budget: f, Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Header.Get("X-API-Key") != "test" || req.URL.Path != "/catalog" {
					t.Error("wrong request")
				}
				if tc.status == 0 {
					return nil, context.DeadlineExceeded
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Retry-After": {"120"}, "Location": {"https://example.invalid/"}}, Body: io.NopCloser(strings.NewReader(`{"fixtures":[]}`))}, nil
			})}}
			before := time.Now()
			_, err := c.Fixtures(t.Context(), "cs2", quota.Allowance{})
			if calls != tc.want || f.calls != tc.want {
				t.Fatal("unexpected attempts")
			}
			if tc.status == 200 && calls == 1 {
				if err != nil || f.finished != 1 {
					t.Fatal("request did not finish")
				}
			} else if !errors.Is(err, ErrDeferred) {
				t.Fatal("expected deferral")
			}
			if tc.status == 429 && f.until.Before(before.Add(120*time.Second)) {
				t.Error("ignored Retry-After")
			}
		})
	}
}
func TestCatalogExcludesUncertainEvents(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows, err := moviEvents([]byte(`{"fixtures":[{"home":"A","away":"B","sport":"esports","kickoff_utc":"2026-01-02T00:00:00Z"},{"home":"C","away":"D","sport":"esports","kickoff_utc":"2026-01-02T00:00:00Z","kickoff_estimated":true}]}`), now)
	if err != nil || len(rows) != 1 || rows[0].BestOf != 0 {
		t.Fatal("unexpected fixture")
	}
	if _, err = moviEvents([]byte(`{"matches":[]}`), now); err == nil {
		t.Fatal("unknown schema accepted")
	}
}

func TestCatalogMatchesRequireConfirmedFormat(t *testing.T) {
	start := time.Now().UTC()
	target := Target{Game: "cs2", Home: "A", Away: "B", Start: start, Kind: "BEST_OF", Size: 3}
	row := Fixture{Game: "cs2", Home: "B", Away: "A", Start: start, BestOf: 3}
	if target.classify([]Fixture{row}) != "matched" || target.classify([]Fixture{row, row}) != "ambiguous" {
		t.Fatal("identity or deduplication")
	}
	row.BestOf = 0
	if target.classify([]Fixture{row}) != "candidate" {
		t.Fatal("unknown format counted")
	}
	row.Start = start.Add(time.Hour)
	if target.classify([]Fixture{row}) != "missing" {
		t.Fatal("old fixture reused")
	}
}

func TestLinkFullMatchPricesOnly(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	rows, err := linkEvents([]byte(`[{"id":"f","home_team":"B","away_team":"A","sport_key":"dota2","status":"scheduled","commence_time":"2026-01-01T12:00:00Z","bookmakers":[{"key":"book","markets":[
 {"key":"h2h_3_way","last_update":"2026-01-01T09:59:00Z","outcomes":[{"name":"B","price":3},{"name":"Draw","price":4},{"name":"A","price":2}]},
 {"key":"h2h_3_way","period":"map1","last_update":"2026-01-01T09:59:00Z","outcomes":[{"name":"B","price":3},{"name":"Draw","price":4},{"name":"A","price":2}]},
 {"key":"h2h_3_way","outcomes":[{"name":"B","price":3},{"name":"Draw","price":4},{"name":"A","price":2}]},
 {"key":"h2h","last_update":"2026-01-01T09:59:00Z","outcomes":[{"name":"B","price":3},{"name":"A","price":2}]}
 ]}]}]`), now)
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	target := Target{Game: "dota2", Start: now.Add(2 * time.Hour), Kind: "FIXED_MAPS", Size: 2, Home: "A", Away: "B"}
	lines := target.winnerLines(rows)
	if len(lines) != 1 || lines[0].First != 2 || lines[0].Second != 3 || lines[0].Draw != 4 || target.classify(rows) != "candidate" {
		t.Fatal("invalid 3-way mapping")
	}
}
