package oddspapi

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

type cache struct {
	data     map[string][]byte
	expires  map[string]time.Time
	requests int
}

func (c *cache) CachedResponse(ctx context.Context, k string, now time.Time) ([]byte, error) {
	body, _, err := c.CachedResponseWithExpiry(ctx, k, now)
	return body, err
}
func (c *cache) CachedResponseWithExpiry(_ context.Context, k string, now time.Time) ([]byte, time.Time, error) {
	expires := c.expires[k]
	if !expires.After(now) {
		return nil, time.Time{}, nil
	}
	return c.data[k], expires, nil
}
func (c *cache) CacheResponse(_ context.Context, k string, b []byte, expires time.Time) error {
	if c.expires == nil {
		c.expires = make(map[string]time.Time)
	}
	c.data[k] = b
	c.expires[k] = expires
	return nil
}
func (c *cache) ReserveRequest(_ context.Context, _ string, _ time.Time, _ int, daily int) (bool, error) {
	if c.requests >= daily {
		return false, nil
	}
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
	line.Outcomes["1759"] = outcome{Players: map[string]selection{"0": {Active: true, Price: 8.5}}}
	f.Odds["bookie"] = bookmaker{Active: true, Markets: map[string]market{"1757": line}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/account" {
			_, _ = w.Write([]byte(`{"subscriptions":[{"plan":"free","is_active":true,"auto_renew":false,"request_limit":250,"request_count":3}]}`))
			return
		}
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
	late := map[common.MatchID]*prediction.OddsSnapshot{}
	p.applyQuotes([]quoteTarget{{match: m, fixture: f, reversed: true}}, []fixture{f}, 17, now, start, late, nil)
	if q, ok := late[m.ID]; !ok || q != nil {
		t.Fatal("price at kickoff was not rejected")
	}
	for range 2 {
		got, err := p.MatchOdds(context.Background(), m, competition.GameCS2)
		if err != nil || got == nil {
			t.Fatalf("odds: %+v %v", got, err)
		}
		if got.Prices["2:0"] != 364 || len(got.Prices) != 4 {
			t.Fatalf("orientation: %+v", got)
		}
	}
	if store.requests != 2 {
		t.Fatalf("requests = %d, want fixtures + batch once", store.requests)
	}
	// Move the fixture so the same cached board predates its final-hour cutoff.
	start = start.Add(5 * time.Minute)
	p.Clock = common.FixedClock(now.Add(10 * time.Minute))
	got, err := p.MatchOdds(context.Background(), m, competition.GameCS2)
	if err != nil || got == nil || !got.ObservedAt.Equal(now.Add(10*time.Minute)) || store.requests != 3 {
		t.Fatalf("final-hour refresh: quote=%+v requests=%d err=%v", got, store.requests, err)
	}
	delete(line.Outcomes, "1763")
	f.Odds["bookie"] = bookmaker{Active: true, Markets: map[string]market{"1757": line}}
	if quote, reason := snapshot(f, "bookie", format, true); quote != nil || reason != "market_incomplete" {
		t.Fatal("partial market accepted")
	}
}

func TestNoPricesFromSuspendedMarketOrAmbiguousFixture(t *testing.T) {
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	f := fixture{ID: "f", Odds: map[string]bookmaker{"bookie": {Active: true, Suspended: true}}}
	if quote, reason := snapshot(f, "bookie", format, false); quote != nil || reason != "bookmaker_suspended" {
		t.Fatal("suspended bookmaker accepted")
	}
	now := time.Now()
	m := competition.Match{ScheduledAt: &now, FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"}}
	f = fixture{ID: "f", First: "A", Second: "B", Sport: 17, Start: now}
	if _, _, reason := matchingFixture([]fixture{f, f}, m, 17); reason != "fixture_ambiguous" {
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
	err := p.getObserved(context.Background(), "fixtures", map[string][]string{}, &out, nil, true, time.Time{})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unsafe error: %v", err)
	}
}

type backoffCache struct {
	*cache
	until time.Time
}

func (c *backoffCache) ProviderBackoff(_ context.Context, _ string, now time.Time) (bool, error) {
	return now.Before(c.until), nil
}
func (c *backoffCache) DeferProvider(_ context.Context, _ string, until time.Time) error {
	c.until = until
	return nil
}
func TestAccessFailureBackoffSharedAcrossProviderInstances(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(http.StatusUnauthorized) }))
	defer server.Close()
	now := time.Now()
	store := &backoffCache{cache: &cache{data: map[string][]byte{}}}
	for range 3 {
		p := &Provider{BaseURL: server.URL, Key: "secret", Client: server.Client(), Cache: store, Clock: common.FixedClock(now)}
		var out []fixture
		err := p.getObserved(context.Background(), "fixtures", map[string][]string{}, &out, nil, true, time.Time{})
		if !errors.Is(err, prediction.ErrOddsDeferred) {
			t.Fatalf("backoff error: %v", err)
		}
	}
	if calls != 1 || store.requests != 1 || !store.until.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("calls=%d requests=%d until=%s", calls, store.requests, store.until)
	}
}

func TestBatchOnlyRequestedTournamentsAndReuseAcrossRegrouping(t *testing.T) {
	now := time.Now().UTC()
	start := now.Add(5 * time.Hour)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	fixtures := []fixture{}
	matches := []competition.Match{}
	for id := 1; id <= 5; id++ {
		line := market{Active: true, Outcomes: map[string]outcome{}}
		for _, outcomeID := range []string{"1757", "1758", "1762", "1763"} {
			line.Outcomes[outcomeID] = outcome{Players: map[string]selection{"0": {Active: true, Price: 2.5}}}
		}
		f := fixture{ID: strconv.Itoa(id), First: fmt.Sprintf("A%d", id), Second: fmt.Sprintf("B%d", id), Tournament: id, Sport: 17, Start: start, Odds: map[string]bookmaker{"book": {Active: true, Markets: map[string]market{"1757": line}}}}
		fixtures = append(fixtures, f)
		if id < 5 {
			matches = append(matches, competition.Match{ID: common.NewMatchID(), ScheduledAt: &start, Format: format, FirstTeam: &competition.Team{Name: f.First}, SecondTeam: &competition.Team{Name: f.Second}})
		}
	}
	calls := 0
	batches := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/account" {
			_, _ = w.Write([]byte(`{"subscriptions":[{"plan":"free","is_active":true,"auto_renew":false,"request_limit":250,"request_count":3}]}`))
			return
		}
		calls++
		if r.URL.Path == "/fixtures" {
			_ = json.NewEncoder(w).Encode(fixtures)
			return
		}
		ids := r.URL.Query().Get("tournamentIds")
		batches = append(batches, ids)
		if len(strings.Split(ids, ",")) > 3 || strings.Contains(ids, "5") {
			t.Errorf("unneeded batch %s", ids)
		}
		priced := []fixture{}
		for _, f := range fixtures {
			for _, id := range strings.Split(ids, ",") {
				if id == strconv.Itoa(f.Tournament) {
					priced = append(priced, f)
				}
			}
		}
		_ = json.NewEncoder(w).Encode(priced)
	}))
	defer server.Close()
	store := &cache{data: map[string][]byte{}}
	p := &Provider{BaseURL: server.URL, Key: "secret", Bookmaker: "book", Client: server.Client(), Cache: store, Clock: common.FixedClock(now)}
	quotes, err := p.MatchOddsBatch(context.Background(), matches, competition.GameCS2)
	if err != nil || len(quotes) != 4 {
		t.Fatalf("quotes=%v err=%v", quotes, err)
	}
	for _, m := range matches {
		if !quotes[m.ID].Matches(format) {
			t.Fatalf("missing quote for %s", m.ID.Value)
		}
	}
	if calls != 3 || len(batches) != 2 {
		t.Fatalf("calls=%d batches=%v", calls, batches)
	}
	if _, err := p.MatchOddsBatch(context.Background(), []competition.Match{matches[3], matches[1]}, competition.GameCS2); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("regrouping reloaded cached tournaments: %d", calls)
	}
	unknown := competition.Match{ID: common.NewMatchID()}
	if _, err := p.MatchOdds(context.Background(), unknown, competition.GameCS2); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatal("unknown teams consumed a request")
	}
}

func TestDailyQuotaReservesTwoRequestsForFinalHour(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	store := &cache{}
	provider := &Provider{Cache: store}
	for range 5 {
		if err := provider.reserveRequest(ctx, now, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := provider.reserveRequest(ctx, now, false); !errors.Is(err, prediction.ErrOddsQuota) {
		t.Fatalf("early request used the reserved quota: %v", err)
	}
	for range 2 {
		if err := provider.reserveRequest(ctx, now, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := provider.reserveRequest(ctx, now, true); !errors.Is(err, prediction.ErrOddsQuota) {
		t.Fatalf("late request exceeded the total quota: %v", err)
	}
}

func TestAccountGuard(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"subscriptions":[{"plan":"free","is_active":true,"auto_renew":false,"request_limit":250,"request_count":220}]}`,
		`{"subscriptions":[{"plan":"free","is_active":true,"auto_renew":false,"request_limit":100,"request_count":100}]}`,
		`{"subscriptions":[{"plan":"free","is_active":true,"auto_renew":true,"request_limit":250,"request_count":0}]}`,
		`{"subscriptions":[{"plan":"paid","is_active":true,"auto_renew":false,"request_limit":250,"request_count":0}]}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/account" {
				t.Error("unexpected data request")
			}
			_, _ = w.Write([]byte(body))
		}))
		p := Provider{Client: server.Client(), BaseURL: server.URL, Cache: &cache{data: map[string][]byte{}}, Clock: common.SystemUTCClock()}
		err := p.getObserved(t.Context(), "fixtures", url.Values{}, &[]fixture{}, nil, false, time.Time{})
		server.Close()
		if !errors.Is(err, prediction.ErrOddsDeferred) {
			t.Fatalf("expected deferred, got %v", err)
		}
	}
}

func TestCacheAgeByResponseType(t *testing.T) {
	now := time.Now().UTC()
	store := &cache{data: map[string][]byte{}}
	p := Provider{Cache: store}
	for _, tc := range []struct {
		key      string
		ttl, age time.Duration
		hit      bool
	}{
		{"ODDSPAPI:fixtures?sport=1", fixtureCacheTTL, 90 * time.Minute, true},
		{"ODDSPAPI:TOURNAMENT:1", oddsCacheTTL, 30 * time.Minute, true},
		{"ODDSPAPI:TOURNAMENT:1", oddsCacheTTL, 31 * time.Minute, false},
		{"ODDSPAPI:odds?", oddsCacheTTL, -time.Minute, false},
	} {
		at := now.Add(-tc.age)
		if err := store.CacheResponse(context.Background(), tc.key, []byte("[]"), at.Add(tc.ttl)); err != nil {
			t.Fatal(err)
		}
		raw, seen, err := p.cachedResponseSince(context.Background(), tc.key, now, time.Time{})
		if err != nil || (len(raw) > 0) != tc.hit || (tc.hit && !seen.Equal(at)) {
			t.Fatalf("cache age: %+v %v %v", tc, seen, err)
		}
	}
}

func TestRepricedFixtureMustStillBeUniqueAndPrematch(t *testing.T) {
	now := time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)
	start := now.Add(20 * time.Minute)
	match := competition.Match{ID: common.NewMatchID(), ScheduledAt: &start, FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"}, Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 1}}
	line := market{Active: true, Outcomes: map[string]outcome{}}
	for _, key := range []string{"171", "172"} {
		line.Outcomes[key] = outcome{Players: map[string]selection{"0": {Active: true, Price: 1.9}}}
	}
	f := fixture{ID: "one", Tournament: 1, Sport: 17, Start: start, First: "A", Second: "B", Odds: map[string]bookmaker{"book": {Active: true, Markets: map[string]market{"171": line}}}}
	early, changed := f, f
	early.Start = now.Add(time.Minute)
	changed.Tournament = 2
	provider := Provider{Bookmaker: "book"}
	seen := early.Start
	for _, tc := range []struct {
		name  string
		rows  []fixture
		at    time.Time
		valid bool
	}{
		{"before corrected start", []fixture{early}, seen.Add(-time.Second), true},
		{"at corrected start", []fixture{early}, seen, false},
		{"after corrected start", []fixture{early}, seen.Add(time.Second), false},
		{"changed tournament", []fixture{changed}, seen, false},
		{"duplicate", []fixture{f, f}, seen, false},
		{"unknown time", []fixture{f}, time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quotes := map[common.MatchID]*prediction.OddsSnapshot{}
			reasons := map[common.MatchID]string{}
			provider.applyQuotes([]quoteTarget{{match: match, fixture: f}}, tc.rows, 17, now, tc.at, quotes, reasons)
			if q, ok := quotes[match.ID]; !ok || (q != nil) != tc.valid || (reasons[match.ID] == "") != tc.valid {
				t.Fatal("incorrect board admission")
			}
		})
	}
}

func TestMissingFixtureReasonsDoNotRelaxMatching(t *testing.T) {
	now := time.Now()
	m := competition.Match{ScheduledAt: &now, FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"}}
	other := fixture{Sport: 17, Start: now, First: "A", Second: "C"}
	moved := fixture{Sport: 17, Start: now.Add(31 * time.Minute), First: "B", Second: "A"}
	for _, tc := range []struct {
		fixtures []fixture
		reason   string
	}{
		{nil, "fixture_missing"},
		{[]fixture{other}, "fixture_teams_unmatched"},
		{[]fixture{other, moved}, "fixture_schedule_mismatch"},
		{[]fixture{moved, other}, "fixture_schedule_mismatch"},
	} {
		if _, _, reason := matchingFixture(tc.fixtures, m, 17); reason != tc.reason {
			t.Errorf("reason %s, want %s", reason, tc.reason)
		}
	}
}
