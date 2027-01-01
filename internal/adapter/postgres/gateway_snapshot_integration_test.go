//go:build integration

package postgres_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/platform/common"
)

func TestGatewaySnapshots(t *testing.T) {
	pool, ctx, _ := pendingPollFixture(t)
	var peers []*pgxpool.Pool
	var states []*pg.StateSampler
	var activities []*pg.ActivitySampler
	for range 3 {
		cfg := pool.Config()
		cfg.MaxConns = 1
		peer, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer peer.Close()
		peers = append(peers, peer)
		reg := prometheus.NewRegistry()
		states = append(states, pg.NewStateSampler(reg, peer))
		activities = append(activities, pg.NewActivitySampler(reg, peer, common.SystemUTCClock()))
	}
	sample := func() {
		var wg sync.WaitGroup
		for i := range peers {
			wg.Go(func() {
				states[i].SampleShared(ctx)
				activities[i].SampleShared(ctx)
			})
		}
		wg.Wait()
	}
	// Avoid splitting the concurrent callers across two UTC minute windows.
	if _, err := pool.Exec(ctx, `SELECT pg_sleep(2) WHERE extract(second FROM now())>=58`); err != nil {
		t.Fatal(err)
	}
	sample()
	state, ok := states[0].DeliveryHealth()
	if !ok {
		t.Fatal("state unavailable")
	}
	activity, ok := activities[0].Activity()
	if !ok || activity.Windows[0].Predictions != 4 {
		t.Fatal("activity unavailable")
	}
	var executions int
	for i, peer := range peers {
		if v, ok := states[i].DeliveryHealth(); !ok || v != state {
			t.Fatal("state differs")
		}
		if v, ok := activities[i].Activity(); !ok || v != activity {
			t.Fatal("activity differs")
		}
		var n int
		if err := peer.QueryRow(ctx, `SELECT coalesce(sum(generic_plans+custom_plans),0)
 FROM pg_prepared_statements WHERE statement LIKE 'WITH unavailable AS (%' OR statement LIKE '%voted AS MATERIALIZED (%' AND statement NOT LIKE '%pg_prepared_statements%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		executions += n
	}
	if executions != 2 {
		t.Fatalf("aggregate executions %d", executions)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	states[0].SampleShared(cancelled)
	if _, ok := states[0].DeliveryHealth(); ok {
		t.Fatal("cancelled read reported healthy")
	}
	if _, err := pool.Exec(ctx, `UPDATE gateway_snapshot SET sampled_at=now()-interval '1 hour'; DELETE FROM prediction_vote`); err != nil {
		t.Fatal(err)
	}
	sample()
	if v, ok := states[0].DeliveryHealth(); !ok || !v.At.After(state.At) {
		t.Fatal("state not refreshed")
	}
	if v, ok := activities[0].Activity(); !ok || !v.At.After(activity.At) || v.Windows[0].Predictions != 0 {
		t.Fatal("stale activity")
	}
}

func TestGatewaySnapshotsLostOwner(t *testing.T) {
	pool, ctx := newTestPool(t)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	owner, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Rollback(ctx) }()
	if _, err = owner.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", common.AdvisoryLockKey("cs2predictor:gateway-snapshot:database-state:v1")); err != nil {
		t.Fatal(err)
	}
	if _, err = owner.Exec(ctx, `INSERT INTO gateway_snapshot VALUES('database-state:v1',now(),'{}')`); err != nil {
		t.Fatal(err)
	}
	pid := owner.Conn().PgConn().PID()
	sampler := pg.NewStateSampler(prometheus.NewRegistry(), pool)
	done := make(chan struct{})
	go func() { defer close(done); sampler.SampleShared(ctx) }()
	for {
		var blocked bool
		if err = pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, int32(pid)).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err = pool.Exec(ctx, "SELECT pg_terminate_backend($1)", int32(pid)); err != nil {
		t.Fatal(err)
	}
	<-done
	if _, ok := sampler.DeliveryHealth(); !ok {
		t.Fatal("waiter did not recover after owner disconnect")
	}
}
