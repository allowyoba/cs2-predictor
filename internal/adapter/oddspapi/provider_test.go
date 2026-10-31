package oddspapi

import (
	"context"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type cache struct {
	data     map[string][]byte
	requests int
}

func (c *cache) CachedResponse(_ context.Context, k string, _ time.Time) ([]byte, error) {
	return c.data[k], nil
}
func (c *cache) CacheResponse(_ context.Context, k string, b []byte, _ time.Time) error {
	c.data[k] = b
	return nil
}
func (c *cache) ReserveRequest(_ context.Context, _ string, _ time.Time, _, _ int) (bool, error) {
	c.requests++
	return true, nil
}

func TestPricesOrientationCompletenessAndSharedCache(t *testing.T) {
	now := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	start := now.Add(time.Hour)
	f := fixture{ID: "f", First: "B", Second: "A", Tournament: 1, Sport: 17, Start: start, Odds: map[string]bookmaker{}}
	line := market{Active: true, Outcomes: map[string]outcome{}}
	for i, id := range []string{"1757", "1758", "1762", "1763"} {
		line.Outcomes[id] = outcome{Players: map[string]selection{"0": {Active: true, Price: 1.64 + float64(i)}}}
	}
	f.Odds["bookie"] = bookmaker{Active: true, Markets: map[string]market{"1757": line}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apiKey") != "secret" {
			t.Error("missing key")
		}
		_ = json.NewEncoder(w).Encode([]fixture{f})
	}))
	defer server.Close()
	store := &cache{data: map[string][]byte{}}
	p := &Provider{BaseURL: server.URL, Key: "secret", Bookmaker: "bookie", Client: server.Client(), Cache: store, Clock: common.FixedClock(now)}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	m := competition.Match{ID: common.NewMatchID(), ScheduledAt: &start, Format: format, FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"}}
	for range 2 {
		got, err := p.MatchOdds(context.Background(), m, competition.GameCS2)
		if err != nil || got == nil {
			t.Fatalf("odds: %+v %v", got, err)
		}
		if got.Prices["2:0"] != 364 {
			t.Fatalf("orientation: %+v", got)
		}
	}
	if store.requests != 2 {
		t.Fatalf("requests = %d, want fixtures + batch once", store.requests)
	}
	delete(line.Outcomes, "1763")
	f.Odds["bookie"] = bookmaker{Active: true, Markets: map[string]market{"1757": line}}
	if snapshot(f, "bookie", format, true) != nil {
		t.Fatal("partial market accepted")
	}
}

func TestNoPricesFromSuspendedMarketOrAmbiguousFixture(t *testing.T) {
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	f := fixture{ID: "f", Odds: map[string]bookmaker{"bookie": {Active: true, Suspended: true}}}
	if snapshot(f, "bookie", format, false) != nil {
		t.Fatal("suspended bookmaker accepted")
	}
	now := time.Now()
	m := competition.Match{ScheduledAt: &now, FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"}}
	f = fixture{ID: "f", First: "A", Second: "B", Sport: 17, Start: now}
	if _, _, ok := findFixture([]fixture{f, f}, m, 17); ok {
		t.Fatal("ambiguous fixture accepted")
	}
}

func TestRequestErrorDoesNotLeakAPIKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("secret"))
	}))
	defer server.Close()
	p := &Provider{BaseURL: server.URL, Key: "secret", Client: server.Client(), Cache: &cache{data: map[string][]byte{}}, Clock: common.SystemUTCClock()}
	var out []fixture
	err := p.get(context.Background(), "fixtures", map[string][]string{}, time.Hour, &out)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unsafe error: %v", err)
	}
}
