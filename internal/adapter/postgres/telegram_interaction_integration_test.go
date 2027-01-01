//go:build integration

package postgres_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	pg "cybersport-predictor/internal/adapter/postgres"
)

func TestTelegramInteraction(t *testing.T) {
	pool, ctx := newTestPool(t)
	replica := func() pg.TelegramInteraction {
		peer, err := pgxpool.NewWithConfig(ctx, pool.Config())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(peer.Close)
		return pg.TelegramInteraction{Pool: peer, Step: time.Minute, Burst: 4}
	}
	peers := []pg.TelegramInteraction{replica(), replica(), replica()}
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			allowed, err := peers[i%3].Admit(ctx, 1, 1)
			if err != nil {
				t.Error(err)
			}
			if allowed {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if n := admitted.Load(); n != 4 {
		t.Fatalf("burst %d", n)
	}
	restarted := replica()
	check := func(bot, user int64, want bool) {
		t.Helper()
		got, err := restarted.Admit(ctx, bot, user)
		if err != nil || got != want {
			t.Fatalf("allowed=%v want=%v err=%v", got, want, err)
		}
	}
	check(1, 1, false)
	check(2, 1, true)
	check(1, 2, true)
	if _, err := pool.Exec(ctx, `UPDATE telegram_interaction SET full_at=now()+interval '170 seconds' WHERE bot_id=1 AND actor_id=1;
 INSERT INTO telegram_interaction SELECT 3,i,now()-interval '11 minutes' FROM generate_series(1,12) i`); err != nil {
		t.Fatal(err)
	}
	check(1, 1, true)
	check(1, 1, false)
	var stale int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM telegram_interaction WHERE bot_id=3").Scan(&stale); err != nil || stale != 4 {
		t.Fatalf("stale=%d err=%v", stale, err)
	}
	if _, err := pg.NewRetentionRepository(pool).DeleteProcessedUpdatesBefore(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM telegram_interaction").Scan(&stale); err != nil || stale != 3 {
		t.Fatalf("remaining=%d err=%v", stale, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if allowed, err := restarted.Admit(canceled, 1, 3); err == nil || allowed {
		t.Fatal("cancelled reservation admitted")
	}
}
