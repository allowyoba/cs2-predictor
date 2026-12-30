//go:build integration

package postgres_test

import (
	"context"
	"testing"

	pg "cybersport-predictor/internal/adapter/postgres"
)

func TestRunInTxRollsBackWhenCallbackPanics(t *testing.T) {
	pool, ctx := newTestPool(t)
	dedup := pg.NewUpdateDeduplicator(pool)
	before := pool.Stat().AcquiredConns()
	const updateID = 8342
	const sentinel = "simulated callback panic"

	func() {
		defer func() {
			if got := recover(); got != sentinel {
				t.Fatalf("recovered = %v, want callback panic", got)
			}
		}()
		_ = pg.RunInTx(ctx, pool, func(txCtx context.Context) error {
			if claimed, err := dedup.Claim(txCtx, updateID); err != nil || !claimed {
				t.Fatalf("could not write inside transaction: %v, %v", claimed, err)
			}
			panic(sentinel)
		})
	}()

	if after := pool.Stat().AcquiredConns(); after != before {
		t.Fatalf("acquired connections after panic = %d, want %d", after, before)
	}
	if claimed, err := dedup.Claim(ctx, updateID); err != nil || !claimed {
		t.Fatalf("transaction write was not rolled back: %v, %v", claimed, err)
	}
}
