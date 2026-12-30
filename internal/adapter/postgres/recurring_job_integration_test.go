//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	pg "cybersport-predictor/internal/adapter/postgres"
)

func TestRecurringJobTakeover(t *testing.T) {
	pool, ctx := newTestPool(t)
	job := pg.NewRecurringJob(pool, "sweep", 1)
	var group sync.WaitGroup
	for range 3 {
		group.Go(func() {
			if err := job.Schedule(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if _, err := pool.Exec(ctx, "UPDATE recurring_job SET scheduled_at=scheduled_at-interval '2 minutes'"); err != nil {
		t.Fatal(err)
	}
	var applied atomic.Int64
	work := func(tx context.Context) (int, error) {
		if !pg.InTransaction(tx) {
			return 0, errors.New("missing transaction")
		}
		applied.Add(1)
		return 7, nil
	}
	if claimed, _, err := pg.NewRecurringJob(pool, "sweep", 2).Run(ctx, work); claimed || err != nil {
		t.Fatal("version mismatch", err)
	}
	claimed, n, err := job.Run(ctx, func(tx context.Context) (int, error) {
		if err := job.Schedule(ctx); err != nil {
			return 0, err
		}
		if got, _, err := job.Run(ctx, work); err != nil || got {
			return 0, errors.New("live lease replaced")
		}
		if _, err := pool.Exec(ctx, "UPDATE recurring_job SET lease_until=clock_timestamp()-interval '1 second'"); err != nil {
			return 0, err
		}
		for range 3 {
			group.Go(func() {
				other := pg.NewRecurringJob(pool, "sweep", 1)
				won, count, err := other.Run(ctx, work)
				if err != nil || (won && count != 7) {
					t.Error("takeover", err)
				}
			})
		}
		group.Wait()
		return 9, nil
	})
	if !claimed || n != 0 || !errors.Is(err, pg.ErrJobSuperseded) || applied.Load() != 1 {
		t.Fatal("lost fencing", claimed, n, err, applied.Load())
	}
	if err := job.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	if won, count, err := job.Run(ctx, work); !won || count != 7 || err != nil {
		t.Fatal("next run", err)
	}
}

func TestRecurringJobRetryBudget(t *testing.T) {
	pool, ctx := newTestPool(t)
	job := pg.NewRecurringJob(pool, "retry", 1)
	if err := job.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("transient")
	work := func(context.Context) (int, error) { return 1, failure }
	for range 3 {
		if claimed, n, err := job.Run(ctx, work); !claimed || n != 0 || !errors.Is(err, failure) {
			t.Fatal("failed run", err)
		}
		if claimed, _, err := job.Run(ctx, work); claimed || err != nil {
			t.Fatal("ignored backoff", err)
		}
		if _, err := pool.Exec(ctx, "UPDATE recurring_job SET available_at=now()-interval '1 minute'"); err != nil {
			t.Fatal(err)
		}
	}
	if claimed, _, err := job.Run(ctx, work); claimed || !errors.Is(err, pg.ErrJobExhausted) {
		t.Fatal("unbounded retry", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE recurring_job SET scheduled_at=scheduled_at-interval '2 minutes'"); err != nil {
		t.Fatal(err)
	}
	if err := job.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	assertPollDeliveryState(t, ctx, pool, "recurring_jobs_failed_15m", 1)
	assertPollDeliveryState(t, ctx, pool, "recurring_jobs_stale", 0)
	var ok bool
	if err := pool.QueryRow(ctx, "SELECT failed_runs=1 AND failed_at IS NOT NULL AND finished_at IS NULL AND attempts=0 FROM recurring_job").Scan(&ok); err != nil || !ok {
		t.Fatal("lost failure history", err)
	}
}
