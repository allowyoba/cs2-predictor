//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
)

func TestRankingRefreshAcrossReplicas(t *testing.T) {
	pool, ctx := newTestPool(t)
	type result struct {
		revision int64
		err      error
	}
	out := make(chan result, 3)
	for range 3 {
		go func() {
			revision, err := pg.NewEnrichmentRepository(pool).ClaimRankingRefresh(ctx, "valve-vrs")
			out <- result{revision, err}
		}()
	}
	var total int64
	for range 3 {
		got := <-out
		if got.err != nil {
			t.Fatal(got.err)
		}
		total += got.revision
	}
	if total != 1 {
		t.Fatal("duplicate claims", total)
	}
	repo := pg.NewEnrichmentRepository(pool)
	if n, err := repo.ClaimRankingRefresh(ctx, "opendota-rankings"); err != nil || n != 1 {
		t.Fatal("source blocked", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE ranking_refresh SET next_at=now()-interval '1 second' WHERE job='valve-vrs'"); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.ClaimRankingRefresh(ctx, "valve-vrs"); err != nil || n != 2 {
		t.Fatal("failed takeover", err)
	}
	if err := repo.FinishRankingRefresh(ctx, "valve-vrs", 1, time.Hour); err == nil {
		t.Fatal("stale worker acknowledged")
	}
	if err := repo.FinishRankingRefresh(ctx, "valve-vrs", 2, 6*time.Hour); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := pool.QueryRow(ctx, "SELECT next_at>now()+interval '5 hours' FROM ranking_refresh WHERE job='valve-vrs'").Scan(&ok); err != nil || !ok {
		t.Fatal("lost refresh interval", err)
	}
	if n, err := pg.NewEnrichmentRepository(pool).ClaimRankingRefresh(ctx, "valve-vrs"); err != nil || n != 0 {
		t.Fatal("restart bypassed cooldown", err)
	}
}
