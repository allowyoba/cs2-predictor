//go:build integration

package postgres_test

import (
	"cybersport-predictor/internal/adapter/shadow"
	"fmt"
	"io"
	"net/http"
	"strings"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/platform/quota"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestShadowAccountBudget(t *testing.T) {
	pool, ctx := newTestPool(t)
	now := time.Now()
	req := quota.Request{Provider: "PROPLINE", Units: 2, MaxBytes: 100, Account: quota.Allowance{ObservedAt: now.Add(-time.Minute), ResetAt: now.Add(time.Hour), Remaining: 4, BytesRemaining: 150}}
	var count atomic.Int32
	var id atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reservation, err := pg.NewOddsRepository(pool).ReserveShadow(ctx, req)
			if err != nil {
				t.Error(err)
			}
			if reservation != 0 {
				count.Add(1)
				id.Store(reservation)
			}
		}()
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatalf("concurrent reservations: %d", count.Load())
	}
	repo := pg.NewOddsRepository(pool)
	if err := repo.FinishShadow(ctx, req.Provider, id.Load(), 40); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishShadow(ctx, req.Provider, id.Load(), 0); err != nil {
		t.Fatal(err)
	}
	if v, err := repo.ReserveShadow(ctx, req); err != nil || v == 0 {
		t.Fatalf("unused bytes: %d %v", v, err)
	}
	if v, err := repo.ReserveShadow(ctx, req); err != nil || v != 0 {
		t.Fatalf("quota overrun: %d %v", v, err)
	}
	req.Provider = "START.GG"
	req.Objects = 1001
	if v, err := repo.ReserveShadow(ctx, req); err != nil || v != 0 {
		t.Fatalf("graph limit: %d %v", v, err)
	}
	req.Objects = 1000
	if err := repo.DeferProvider(ctx, req.Provider, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if v, err := pg.NewOddsRepository(pool).ReserveShadow(ctx, req); err != nil || v != 0 {
		t.Fatalf("backoff lost: %d %v", v, err)
	}
}

type catalogTransport struct{ calls atomic.Int32 }

func (t *catalogTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.calls.Add(1)
	time.Sleep(80 * time.Millisecond)
	b := fmt.Sprintf(`[{"home_team":"A","away_team":"B","commence_time":%q,"extra":"private"}]`, time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339))
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(b))}, nil
}

func TestSharedShadowCatalog(t *testing.T) {
	pool, ctx := newTestPool(t)
	tr := &catalogTransport{}
	now := time.Now()
	account := quota.Allowance{ObservedAt: now.Add(-time.Minute), ResetAt: now.Add(time.Hour), Remaining: 1, BytesRemaining: 2_000_000}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := shadow.Catalog{Source: "PROPLINE", Key: "test-only", Client: shadow.Client{Budget: pg.NewOddsRepository(pool), Transport: tr}}
			rows, err := c.Fixtures(ctx, []string{"cs2", "dota2"}[i%2], account)
			if err != nil || len(rows) != 1 || rows[0].Home != "A" {
				t.Errorf("catalog unavailable: %v", err)
			}
		}()
	}
	wg.Wait()
	if tr.calls.Load() != 1 {
		t.Fatalf("calls=%d", tr.calls.Load())
	}
	repo := pg.NewOddsRepository(pool)
	b, err := repo.CachedResponse(ctx, "shadow:v1:PROPLINE", time.Now())
	if err != nil || len(b) == 0 || strings.Contains(string(b), "private") || strings.Contains(string(b), "test-only") {
		t.Fatal("cache should contain only normalized data")
	}
	if ok, err := repo.PublishCatalog(ctx, "shadow:v1:PROPLINE", []byte("lease:stale"), []byte("null"), now.Add(time.Minute)); err != nil || ok {
		t.Fatal("stale writer replaced newer snapshot")
	}
	var attempts int
	if err := pool.QueryRow(ctx, "SELECT sum(attempts) FROM provider_request_budget WHERE provider='PROPLINE'").Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("attempts=%d %v", attempts, err)
	}
}

func TestFreeAccountProbeUsesOnlyLocalQuota(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewOddsRepository(pool)
	now := time.Now().UTC()
	req := quota.Request{Provider: "ODDSLINK", Units: 1, MaxBytes: 65536, AccountCheck: true}
	if id, err := repo.ReserveShadow(ctx, req); err != nil || id == 0 {
		t.Fatalf("probe %d %v", id, err)
	}
	a := quota.Allowance{ObservedAt: now.Add(-time.Minute), ResetAt: now.Add(time.Hour), Remaining: 1}
	if err := repo.SaveLinkAllowance(ctx, a); err != nil {
		t.Fatal(err)
	}
	loaded, err := pg.NewOddsRepository(pool).ShadowAccount(ctx, "ODDSLINK")
	if err != nil || loaded.Remaining != 1 {
		t.Fatal("allowance lost")
	}
	req.AccountCheck = false
	req.Account = loaded
	if id, err := repo.ReserveShadow(ctx, req); err != nil || id == 0 {
		t.Fatalf("free probe consumed the final metered unit: %d %v", id, err)
	}
	req.AccountCheck = true
	if id, err := repo.ReserveShadow(ctx, req); err != nil || id != 0 {
		t.Fatalf("probe bypassed minute cap: %d %v", id, err)
	}
}
