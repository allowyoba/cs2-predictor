//go:build integration

package postgres_test

import (
	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/platform/quota"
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
