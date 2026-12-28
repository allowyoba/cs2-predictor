package shadow

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"cs2predictor/internal/platform/quota"
)

type usageStore struct {
	a       quota.Allowance
	targets []Target
}

func (s *usageStore) ShadowTargets(context.Context, time.Time) ([]Target, error) {
	return s.targets, nil
}
func (s *usageStore) ShadowAccount(context.Context, string) (quota.Allowance, error) { return s.a, nil }
func (s *usageStore) SaveLinkAllowance(_ context.Context, a quota.Allowance) error {
	s.a = a
	return nil
}
func (s *usageStore) RecordShadowCatalog(context.Context, string, Target, time.Time, string) error {
	return nil
}

func TestLinkRefresh(t *testing.T) {
	for _, tc := range []struct {
		name, plan, cost string
		used, want       int
		failed           bool
	}{
		{"zero cost", "free", "0", 2, 618, false},
		{"exhausted", "free", "0", 620, 0, false},
		{"unexpected charge", "free", "1", 0, 0, true},
		{"unknown cost", "free", "", 0, 0, true},
		{"plan changed", "growth", "0", 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &usageStore{}
			budget := &fakeBudget{}
			calls := 0
			rt := roundTrip(func(req *http.Request) (*http.Response, error) {
				calls++
				if !usageEndpoint(req) || req.Header.Get("X-API-Key") != "sample" {
					t.Fatal("unexpected data request")
				}
				body := fmt.Sprintf(`{"plan":%q,"requests_allowance":1000,"requests_used_this_period":%d,"period_resets_at":%q,"speed_limit_per_second":2,"requests_last_second":0}`, tc.plan, tc.used, time.Now().UTC().Add(48*time.Hour).Format(time.RFC3339))
				return &http.Response{StatusCode: 200, Header: http.Header{"X-Requests-Last": {tc.cost}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			o := Observer{Store: store, Catalog: Catalog{Source: "ODDSLINK", Key: "sample", Client: Client{Transport: rt, Budget: budget}}}
			if err := o.sample(t.Context()); err != nil || calls != 0 {
				t.Fatal("requested usage without audience")
			}
			a, err := o.allowance(t.Context())
			if (err != nil) != tc.failed || a.Remaining != tc.want || calls != 1 {
				t.Fatalf("remaining %d calls %d err %v", a.Remaining, calls, err)
			}
			if tc.failed {
				if budget.until.IsZero() {
					t.Fatal("no backoff")
				}
				return
			}
			if _, err = o.allowance(t.Context()); err != nil || calls != 1 {
				t.Fatal("repeated account check")
			}
		})
	}
}
