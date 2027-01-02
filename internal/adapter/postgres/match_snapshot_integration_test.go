//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestGlobalSnapshotOwnership(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewCompetitionRepository(pool)
	type result struct {
		revision int64
		err      error
	}
	start := make(chan struct{})
	claims := make(chan result, 3)
	for range 3 {
		go func() {
			<-start
			rev, err := pg.NewCompetitionRepository(pool).BeginSnapshot(ctx, time.Minute)
			claims <- result{rev, err}
		}()
	}
	close(start)
	var rev int64
	for range 3 {
		r := <-claims
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.revision != 0 {
			if rev != 0 {
				t.Fatal("two producers")
			}
			rev = r.revision
		}
	}
	if rev == 0 {
		t.Fatal("no producer")
	}
	expire := func() {
		if _, err := pool.Exec(ctx, "UPDATE match_snapshot SET next_at=now()-interval '1 second'"); err != nil {
			t.Fatal(err)
		}
	}
	state := competition.SnapshotSchedule{Regular: time.Now().UTC().Truncate(time.Microsecond), FullStarted: true, Retry: []common.EventID{common.NewEventID()}}
	if err := repo.SaveSnapshotSchedule(ctx, rev, state); err != nil {
		t.Fatal(err)
	}
	expire()
	next, err := repo.BeginSnapshot(ctx, time.Minute)
	if err != nil || next <= rev {
		t.Fatal("producer not replaced", err)
	}
	restored, err := pg.NewCompetitionRepository(pool).SnapshotSchedule(ctx, next)
	if err != nil || !restored.Regular.Equal(state.Regular) || !restored.Full.IsZero() || !restored.FullStarted || len(restored.Retry) != 1 || restored.Retry[0] != state.Retry[0] {
		t.Fatal("lost refresh state", err)
	}
	if err := repo.SaveSnapshotSchedule(ctx, rev, competition.SnapshotSchedule{}); err == nil {
		t.Fatal("stale collector changed schedule")
	}
	if err := repo.PublishSnapshot(ctx, rev, []byte("late")); err == nil {
		t.Fatal("accepted late producer")
	}
	if err := repo.PublishSnapshot(ctx, next, []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	expire()
	if rev, err := repo.BeginSnapshot(ctx, time.Minute); rev != 0 || err != nil {
		t.Fatal("fetch ahead", err)
	}
	first, payload, n, err := repo.ReadSnapshot(ctx)
	if err != nil || string(payload) != "fixture" || n != 1 {
		t.Fatal("missing snapshot", err)
	}
	repo = pg.NewCompetitionRepository(pool)
	if rev, _, _, err := repo.ReadSnapshot(ctx); err != nil || rev != 0 {
		t.Fatal("restart bypassed retry delay", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_snapshot SET retry_at=now()"); err != nil {
		t.Fatal(err)
	}
	second, payload, n, err := repo.ReadSnapshot(ctx)
	if err != nil || string(payload) != "fixture" || n != 2 || first >= second {
		t.Fatal("missing replay", err)
	}
	if err := repo.FinishSnapshot(ctx, first, false); err == nil {
		t.Fatal("accepted stale acknowledgement")
	}
	if err := repo.CheckpointSnapshot(ctx, first, []byte("stale")); err == nil {
		t.Fatal("accepted stale checkpoint")
	}
	if err := repo.CheckpointSnapshot(ctx, second, []byte("progress")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_snapshot SET retry_at=now()"); err != nil {
		t.Fatal(err)
	}
	third, payload, n, err := repo.ReadSnapshot(ctx)
	if err != nil || third <= second || n != 2 || string(payload) != "progress" {
		t.Fatal("checkpoint not restored", err)
	}
	second = third
	abort := errors.New("abort")
	if err := pg.RunInTx(ctx, pool, func(tx context.Context) error {
		if err := repo.FinishSnapshot(tx, second, false); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if err := repo.FinishSnapshot(ctx, second, true); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT abandoned FROM match_snapshot WHERE payload IS NULL AND queued_at IS NULL").Scan(&count); err != nil || count != 1 {
		t.Fatal("missing failure marker", err)
	}
	if rev, err := repo.BeginSnapshot(ctx, time.Minute); rev == 0 || err != nil {
		t.Fatal("producer still blocked", err)
	}
}

func TestSnapshotContendedWriterPreservesAttempts(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	repo := pg.NewCompetitionRepository(pool)
	rev, err := repo.BeginSnapshot(ctx, 0)
	if err != nil || rev == 0 {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, "UPDATE esport_match SET poll_schedule_observed_at=now() WHERE id=$1", match.ID.Value); err != nil {
		t.Fatal(err)
	}
	event := match.EventID
	batch, err := json.Marshal(map[string]any{"Version": 1, "Started": time.Now().Add(-time.Hour), "Matches": []competition.Match{match}, "Events": []common.EventID{event}})
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.PublishSnapshot(ctx, rev, batch); err != nil {
		t.Fatal(err)
	}
	consumer := func() *app.CompetitionSynchronization {
		return &app.CompetitionSynchronization{
			Catalog: repo, Snapshots: repo, Lock: pg.NewScheduledLock(pool),
			Metrics: app.NewMetrics(prometheus.NewRegistry()), Log: slog.Default(),
			RunTx: func(ctx context.Context, fn func(context.Context) error) error { return pg.RunInTx(ctx, pool, fn) },
		}
	}
	raceConsumers := func(ctx context.Context) {
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() { consumer().ApplyPendingMatches(ctx) })
		}
		wg.Wait()
	}
	held, err := pg.NewClusterLock(pool).Execute(ctx, "cs2predictor:synchronize-matches", func(owner context.Context) error {
		for range 4 {
			// Advance the retry clock without waiting for real backoff.
			if _, err := pool.Exec(owner, "UPDATE match_snapshot SET retry_at=now() WHERE attempts>0"); err != nil {
				return err
			}
			tick, cancel := context.WithTimeout(owner, 200*time.Millisecond)
			raceConsumers(tick)
			cancel()
			if next, err := repo.BeginSnapshot(owner, 0); err != nil || next != 0 {
				return errors.New("producer admitted during contention")
			}
		}
		return nil
	})
	if !held || err != nil {
		t.Fatal("writer contention", err)
	}
	var ok bool
	if err = pool.QueryRow(ctx, "SELECT payload=$1 AND revision=$2 AND attempts=0 AND abandoned=0 FROM match_snapshot", batch, rev).Scan(&ok); err != nil || !ok {
		t.Fatal("busy writer consumed snapshot", err)
	}
	raceConsumers(ctx)
	if err = pool.QueryRow(ctx, "SELECT payload IS NULL AND revision=$1 AND attempts=0 AND abandoned=0 FROM match_snapshot", rev+1).Scan(&ok); err != nil || !ok {
		t.Fatal("snapshot did not drain", err)
	}
}
