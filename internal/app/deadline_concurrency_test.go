package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type parallelDeadline struct {
	deadlineCheckFixture
	slow   competition.Match
	seen   chan struct{}
	missed atomic.Bool
}

func (p *parallelDeadline) ClaimPollDeadlineChecks(context.Context, time.Time, time.Time, int) ([]competition.MatchDeadlineCheck, error) {
	return []competition.MatchDeadlineCheck{p.check, {MatchID: p.slow.ID, EventID: p.slow.EventID, ExternalID: p.slow.ExternalID, Deadline: *p.slow.ScheduledAt}}, nil
}
func (p *parallelDeadline) MatchForDeadline(ctx context.Context, _ competition.GameCode, external string) (competition.Match, error) {
	if external == p.check.ExternalID {
		return p.result, nil
	}
	select {
	case <-p.seen:
		return p.slow, nil
	case <-ctx.Done():
		p.missed.Store(true)
		return competition.Match{}, ctx.Err()
	}
}
func (p *parallelDeadline) CompletePollDeadlineCheck(_ context.Context, id common.MatchID, _ time.Time) error {
	if id == p.check.MatchID {
		close(p.seen)
	}
	return nil
}

func TestEarlyDeadlineDoesNotWaitForSlowRequest(t *testing.T) {
	f := newMatchSyncFixture(t)
	now := time.Now()
	f.sync.Clock = &mutableClock{t: now}
	f.sync.Lock = lockByName{}
	cat := f.sync.Catalog.(*fakeSyncCatalog)
	a := scheduledMatch(f.event.ID, now.Add(time.Second))
	b := scheduledMatch(f.event.ID, now.Add(8*time.Second))
	a.ExternalID, b.ExternalID = "early", "slow"
	cat.matches[a.ID], cat.matches[b.ID] = a, b
	store := &parallelDeadline{deadlineCheckFixture: deadlineCheckFixture{catalog: cat, result: a, check: competition.MatchDeadlineCheck{
		MatchID: a.ID, EventID: a.EventID, ExternalID: a.ExternalID, Deadline: *a.ScheduledAt,
	}}, slow: b, seen: make(chan struct{})}
	f.sync.DeadlineChecks, f.sync.DeadlineProvider = store, store
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	f.sync.CheckPollDeadlines(ctx)
	if store.missed.Load() || cat.matches[a.ID].PollScheduleObservedAt == nil || cat.matches[b.ID].PollScheduleObservedAt == nil {
		t.Fatal("slow provider blocked another poll")
	}
}

type delayedDeadline struct {
	deadlineCheckFixture
	locks  lockByName
	next   competition.Match
	locked bool
}

func (d *delayedDeadline) MatchForDeadline(_ context.Context, _ competition.GameCode, _ string) (competition.Match, error) {
	d.locked = d.locks["cs2predictor:"+matchSyncLock]
	d.catalog.matches[d.next.ID] = d.next
	return d.result, nil
}

func TestDeadlineNetworkDoesNotHoldWriteLockOrReplaceFreshData(t *testing.T) {
	f := newMatchSyncFixture(t)
	now := time.Now()
	locks := lockByName{}
	f.sync.Lock = locks
	f.sync.Clock = &mutableClock{t: now}
	cat := f.sync.Catalog.(*fakeSyncCatalog)
	a := scheduledMatch(f.event.ID, now.Add(15*time.Second))
	a.ExternalID = "A"
	cat.matches[a.ID] = a
	next := a
	next.Status = competition.MatchRunning
	completed := false
	store := &delayedDeadline{deadlineCheckFixture: deadlineCheckFixture{catalog: cat, result: a, completed: &completed, check: competition.MatchDeadlineCheck{
		MatchID: a.ID, EventID: a.EventID, ExternalID: a.ExternalID, Deadline: *a.ScheduledAt,
	}}, locks: locks, next: next}
	f.sync.DeadlineChecks, f.sync.DeadlineProvider = store, store
	f.sync.CheckPollDeadlines(t.Context())
	if store.locked || completed || cat.matches[a.ID].Status != competition.MatchRunning || cat.matches[a.ID].PollScheduleObservedAt != nil {
		t.Fatal("stale response changed the live match or blocked writes")
	}
}

type contestedMatchLock struct{ busy int }

func (l *contestedMatchLock) Execute(ctx context.Context, _ string, run func(context.Context) error) (bool, error) {
	if l.busy > 0 {
		l.busy--
		return false, nil
	}
	return true, run(ctx)
}
func TestMatchLockBoundedWaitDoesNotCancelActiveWrites(t *testing.T) {
	lock := &contestedMatchLock{busy: 3}
	s := &CompetitionSynchronization{Lock: lock, Metrics: NewMetrics(prometheus.NewRegistry())}
	const op = "settlement_lock"
	ran := 0
	run := func(ctx context.Context) error {
		ran++
		if _, ok := ctx.Deadline(); ok {
			t.Fatal("lock wait budget escaped into settlement")
		}
		return nil
	}
	got, err := s.withMatchLock(context.Background(), op, time.Second, time.Millisecond, run)
	if !got || err != nil || ran != 1 {
		t.Fatal("short lock contention skipped retry")
	}
	lock.busy = 100
	got, err = s.withMatchLock(t.Context(), op, 5*time.Millisecond, time.Millisecond, run)
	if got || err != nil || ran != 1 || testutil.ToFloat64(s.Metrics.BusinessCalls.WithLabelValues(op, "timeout")) != 1 {
		t.Fatal("lock timeout not recorded")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err = s.withMatchLock(ctx, op, time.Second, time.Second, run); got || err != context.Canceled {
		t.Fatal("shutdown ignored")
	}
}
