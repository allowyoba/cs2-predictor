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

	"cs2predictor/internal/domain/competition"
)

type testRequestBudget struct {
	token         string
	until         time.Time
	deadlineCheck bool
}

func (b *testRequestBudget) Reserve(_ context.Context, token string, deadlineCheck bool) (bool, error) {
	b.token, b.deadlineCheck = token, deadlineCheck
	return b.until.IsZero(), nil
}

func (b *testRequestBudget) Cooldown(_ context.Context, _ string, until time.Time) error {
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
		if err := provider.observeQuota(context.Background(), "test", resp); err != nil || !budget.until.Equal(tc.want) {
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
