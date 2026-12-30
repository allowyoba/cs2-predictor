package shadow

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/platform/quota"
)

type usageStore struct {
	a       quota.Allowance
	targets []Target
}

func (s *usageStore) ShadowTargets(context.Context, time.Time, string) ([]Target, error) {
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

func TestLinkSchedulingOverDay(t *testing.T) {
	start := time.Now().UTC().Add(24 * time.Hour)
	for phase := 0; phase < 5; phase++ {
		for _, fresh := range []bool{false, true} {
			target := Target{Game: "cs2", Kind: "BEST_OF", Size: 3, Start: start}
			calls := 0
			for lead := 1440 - phase; lead > 0; lead -= 5 {
				now := start.Add(-time.Duration(lead) * time.Minute)
				if !target.linkDue(now) {
					continue
				}
				calls++
				target.Observed = now
				if fresh {
					target.Lines = []oddsmodel.WinnerLine{{Provider: "ODDSLINK", Bookmaker: "test", Market: "h2h", EventID: "fixture", UpdatedAt: now, ReceivedAt: now, First: 2, Second: 2}}
				}
				if target.linkDue(now.Add(time.Second)) {
					t.Fatal("duplicate after restart")
				}
			}
			want := 3
			if fresh {
				want = 2
				for _, lead := range []int{30, 15} {
					if _, n := oddsmodel.WinnerConsensus(target.Lines, start.Add(-time.Duration(lead)*time.Minute), false); n != 1 {
						t.Fatalf("missed T-%d", lead)
					}
				}
			}
			if calls != want {
				t.Fatalf("phase %d fresh %t calls %d", phase, fresh, calls)
			}
		}
	}
}

func TestNotDueSkipsUsage(t *testing.T) {
	now := time.Now().UTC()
	store := &usageStore{targets: []Target{{Game: "cs2", Start: now.Add(14 * time.Minute)}, {Game: "dota2", Start: now.Add(2 * time.Hour), Observed: now.Add(-time.Hour)}}}
	o := Observer{Store: store, Catalog: Catalog{Source: "ODDSLINK", Key: "sample"}}
	if err := o.sampleAt(t.Context(), now); err != nil {
		t.Fatal(err)
	}
}

func TestSamplingOrderAndBatch(t *testing.T) {
	now := time.Now().UTC()
	targets := []Target{
		{Game: "cs2", Start: now.Add(4 * time.Hour)},
		{Game: "dota2", Start: now.Add(37 * time.Minute)},
		{Game: "dota2", Start: now.Add(90 * time.Minute), Observed: now.Add(-time.Hour), Lines: []oddsmodel.WinnerLine{{First: 2}}},
	}
	groups, games := samplingGroups(targets, now, "ODDSLINK")
	if len(games) != 2 || games[0] != "dota2" || len(groups["dota2"]) != 2 || len(groups["dota2"][1].Lines) != 0 {
		t.Fatal("expected a single Dota batch first with no stale lines")
	}
}
