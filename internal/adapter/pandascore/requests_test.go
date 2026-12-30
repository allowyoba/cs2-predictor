package pandascore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
)

type testRequestBudget struct {
	remaining     int
	token         string
	blocked       string
	until         time.Time
	deadlineCheck bool
}

func (b *testRequestBudget) ReserveRequest(_ context.Context, token, resource, route string, deadlineCheck bool) (int64, error) {
	b.token, b.deadlineCheck = token, deadlineCheck
	if b.until.IsZero() || (b.blocked != "account" && b.blocked != token && b.blocked != resource && b.blocked != route) {
		return 1, nil
	}
	return 0, nil
}

func (b *testRequestBudget) ObserveRemaining(_ context.Context, ticket int64, remaining int) error {
	if ticket != 1 {
		return errors.New("wrong reservation")
	}
	b.remaining = remaining
	return nil
}

func (b *testRequestBudget) Cooldown(_ context.Context, key string, until time.Time) error {
	b.blocked = key
	b.until = until
	return nil
}

func TestMatchForDeadlineUsesScheduleAndRecordsQuota(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	start := now.Add(time.Hour)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/matches/42" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		w.Header().Set("X-Rate-Limit-Remaining", "0")
		w.Header().Set("Retry-After", "30")
		_, _ = fmt.Fprintf(w, `{"id":42,"status":"not_started","serie":{"id":7},"begin_at":%q,"scheduled_at":%q}`,
			now.Format(time.RFC3339), start.Format(time.RFC3339))
	}))
	defer server.Close()
	config := DefaultConfig()
	config.BaseURL, config.Token = server.URL, "test-token"
	provider := NewProvider(config, server.Client())
	budget := &testRequestBudget{}
	provider.Budget, provider.now = budget, func() time.Time { return now }
	match, err := provider.MatchForDeadline(context.Background(), competition.GameCS2, "42")
	if err != nil || match.ScheduledAt == nil || !match.ScheduledAt.Equal(start) || match.ActualStartedAt != nil {
		t.Fatalf("match = %+v, %v", match, err)
	}
	if !budget.deadlineCheck || budget.token == "" || strings.Contains(budget.token, config.Token) || !budget.until.Equal(now.Add(30*time.Second)) {
		t.Fatalf("budget = %+v", budget)
	}
	if _, err := provider.MatchForDeadline(context.Background(), competition.GameCS2, "42"); err != ErrRequestBudget || calls != 1 {
		t.Fatalf("request should be blocked before HTTP; err=%v requests=%d", err, calls)
	}
}

func TestObserveQuotaHonorsZeroAndExpiredRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		header string
		want   time.Time
	}{
		{" 0 ", now},
		{now.Add(-time.Second).Format(http.TimeFormat), now},
		{"invalid", now.Add(time.Hour)},
	} {
		budget := &testRequestBudget{}
		provider := &Provider{Budget: budget, now: func() time.Time { return now }}
		resp := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {tc.header}}}
		if err := provider.observeQuota(context.Background(), "test", "resource", resp); err != nil || !budget.until.Equal(tc.want) {
			t.Fatalf("Retry-After %q: until=%v, want %v, error=%v", tc.header, budget.until, tc.want, err)
		}
	}
}

func TestPandaScoreReportsQuotaAndRejectsOversizedResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/matches/42" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		chunk := strings.Repeat("x", 1<<20)
		for range 17 {
			if _, err := fmt.Fprint(w, chunk); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	config := DefaultConfig()
	config.BaseURL, config.Token = server.URL, "test-token"
	provider := NewProvider(config, server.Client())
	if _, err := provider.MatchForDeadline(context.Background(), competition.GameCS2, "42"); !errors.Is(err, ErrRequestBudget) {
		t.Fatalf("provider quota result: %v", err)
	}
	if _, err := provider.MatchForDeadline(context.Background(), competition.GameCS2, "43"); err == nil || !strings.Contains(err.Error(), "response exceeded") {
		t.Fatalf("oversized response result: %v", err)
	}
}

func TestProviderErrorPrivacyAndSharedRetry(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		status int
		retry  string
		pause  time.Duration
	}{
		{503, "45", 45 * time.Second},
		{503, now.Add(time.Minute).Format(http.TimeFormat), time.Minute},
		{503, "broken", 0},
		{404, "60", 0},
		{401, "", time.Minute},
		{403, "", 0},
		{429, "", time.Hour},
	} {
		t.Run(fmt.Sprintf("%d_%s", tc.status, tc.retry), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Retry-After", tc.retry)
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, "private-response ", r.Header.Get("Authorization"))
			}))
			defer server.Close()
			config := DefaultConfig()
			config.BaseURL, config.Token = server.URL, "private-token"
			p := NewProvider(config, server.Client())
			b := &testRequestBudget{}
			p.Budget, p.now = b, func() time.Time { return now }
			_, _, err := p.get(t.Context(), server.URL+"/private-path?filter=private-query", false)
			if err == nil || strings.Contains(err.Error(), "private") || !strings.Contains(err.Error(), fmt.Sprint(tc.status)) {
				t.Fatal("missing status or exposed upstream details")
			}
			if tc.pause == 0 {
				if !b.until.IsZero() {
					t.Fatal("unrelated requests blocked")
				}
				return
			}
			if !b.until.Equal(now.Add(tc.pause)) {
				t.Fatalf("cooldown until %v", b.until)
			}
			if _, _, err = p.get(t.Context(), server.URL+"/private-path?filter=private-query", true); !errors.Is(err, ErrRequestBudget) || calls != 1 || strings.Contains(b.blocked, "private") {
				t.Fatal("same resource not protected or private data in key")
			}
			if tc.status == 503 {
				_, err = p.MatchForDeadline(t.Context(), competition.GameCS2, "42")
				if errors.Is(err, ErrRequestBudget) || calls != 2 {
					t.Fatal("independent deadline blocked")
				}
				return
			}
			if _, err = p.MatchForDeadline(t.Context(), competition.GameCS2, "42"); !errors.Is(err, ErrRequestBudget) || calls != 1 {
				t.Fatal("deadline request bypassed provider cooldown")
			}
		})
	}
}

func TestPandaScoreTransportErrorHidesURL(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Token = "test-token"
	p := NewProvider(cfg, http.DefaultClient)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := p.get(ctx, "https://example.invalid/private-path?private-query", false)
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "private") {
		t.Fatal("transport error exposed request details or lost cancellation")
	}
}

func TestMapAccessDeniedAcrossMatchesAndRestarts(t *testing.T) {
	for _, tc := range []struct {
		retry string
		wait  time.Duration
	}{{"", 24 * time.Hour}, {"60", 24 * time.Hour}, {"172800", 48 * time.Hour}} {
		t.Run(tc.wait.String(), func(t *testing.T) {
			now := time.Now()
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if strings.HasSuffix(r.URL.Path, "/games") {
					w.Header().Set("Retry-After", tc.retry)
					w.WriteHeader(http.StatusForbidden)
				}
			}))
			defer server.Close()
			b := &testRequestBudget{}
			get := func(token, path string, deadline bool) error {
				p := NewProvider(Config{BaseURL: server.URL + "/api", Token: token}, server.Client())
				p.now = func() time.Time { return now }
				p.Budget = b
				_, _, err := p.get(t.Context(), p.config.BaseURL+path, deadline)
				return err
			}
			if err := get("fixture", "/csgo/matches/12/games?page=2", false); err == nil || !b.until.Equal(now.Add(tc.wait)) {
				t.Fatal("missing route cooldown", err)
			}
			if err := get("fixture", "/csgo/matches/34/games?page=1", false); !errors.Is(err, ErrRequestBudget) || calls != 1 {
				t.Fatal("repeated denied request", err)
			}
			if err := get("fixture", "/matches/34", true); err != nil {
				t.Fatal(err)
			}
			if err := get("fixture", "/csgo/matches", false); err != nil {
				t.Fatal(err)
			}
			if err := get("other", "/csgo/matches/34/games", false); err == nil || errors.Is(err, ErrRequestBudget) || calls != 4 {
				t.Fatal("unrelated account blocked", err)
			}
		})
	}
}

func TestObservePandaScoreRemaining(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   int
	}{{" 123 ", 123}, {"", 0}, {"bad", 0}, {"-1", 0}, {"2147483648", 0}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Rate-Limit-Remaining", tc.header)
			_, _ = fmt.Fprint(w, "[]")
		}))
		cfg := DefaultConfig()
		cfg.Token = "fixture"
		provider := NewProvider(cfg, server.Client())
		b := &testRequestBudget{}
		provider.Budget = b
		_, _, err := provider.get(t.Context(), server.URL, false)
		server.Close()
		if err != nil || b.remaining != tc.want {
			t.Fatalf("got %d want %d err=%v", b.remaining, tc.want, err)
		}
	}
}
