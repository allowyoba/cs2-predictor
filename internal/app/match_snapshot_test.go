package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type memorySnapshot struct {
	schedule  competition.SnapshotSchedule
	payload   []byte
	attempts  int
	abandoned bool
	fail      bool
}

func (m *memorySnapshot) BeginSnapshot(context.Context, time.Duration) (int64, error) {
	if m.payload != nil {
		return 0, nil
	}
	return 1, nil
}
func (m *memorySnapshot) PublishSnapshot(_ context.Context, _ int64, payload []byte) error {
	m.payload = payload
	return nil
}
func (m *memorySnapshot) ReadSnapshot(context.Context) (int64, []byte, int, error) {
	if m.payload == nil {
		return 0, nil, 0, nil
	}
	m.attempts++
	return 2, m.payload, m.attempts, nil
}
func (m *memorySnapshot) FinishSnapshot(_ context.Context, _ int64, abandon bool) error {
	if m.fail {
		return errors.New("lost ack")
	}
	m.abandoned = abandon
	m.payload = nil
	return nil
}

type occupiedMatchWriter struct{}

func (occupiedMatchWriter) Execute(ctx context.Context, name string, run func(context.Context) error) (bool, error) {
	if name == "cs2predictor:"+matchSyncLock {
		return false, nil
	}
	return true, run(ctx)
}

func TestSnapshotHandoffReplay(t *testing.T) {
	f := newMatchSyncFixture(t)
	q := &memorySnapshot{fail: true}
	f.sync.Snapshots = q
	soon := time.Now().UTC().Add(2 * time.Hour)
	match := syncMatch(f.event.ID, &soon)
	match.GameResults = []competition.GameResult{{WinnerExternalID: "first", DurationSeconds: 1200}}
	match.TournamentVenue = "fixture"
	match.Round = competition.PlayoffRound{Code: "final", Slot: 1}
	before := soon.Add(-3 * time.Hour)
	match.PollScheduleObservedAt = &before
	f.sync.Gateway = gatewayWithMatches(t, []competition.Match{match})
	f.sync.SynchronizeMatches(t.Context())
	if f.gateway.sent != 0 || q.payload == nil {
		t.Fatal("producer performed game work or missed publication")
	}
	var batch matchSnapshot
	if err := json.Unmarshal(q.payload, &batch); err != nil || len(batch.Matches) != 1 {
		t.Fatal("invalid batch", err)
	}
	item := batch.Matches[0]
	if len(item.Games) != 1 || item.Games[0] != match.GameResults[0] || item.Playoff != match.Round || item.Venue != match.TournamentVenue || !item.ScheduleObserved.Equal(before) {
		t.Fatal("lost match details")
	}
	f.sync.Gateway = nil
	f.sync.Lock = occupiedMatchWriter{}
	for range 10 {
		f.sync.ApplyPendingMatches(t.Context())
		f.sync.SynchronizeMatches(t.Context())
	}
	if q.attempts != 0 || q.payload == nil || f.gateway.sent != 0 {
		t.Fatal("writer contention spent an attempt or lost a batch")
	}
	f.sync.Lock = fakeClusterLock{}
	f.sync.ApplyPendingMatches(t.Context())
	if f.gateway.sent != 1 || q.payload == nil {
		t.Fatal("interrupted acknowledgement did not retain batch")
	}
	q.fail = false
	f.sync.ApplyPendingMatches(t.Context())
	if q.payload != nil || f.gateway.sent != 1 || len(f.polls.polls) != 1 {
		t.Fatal("poll duplicate or missing acknowledgement")
	}
}

func TestSnapshotCannotUndoDeadlineReschedule(t *testing.T) {
	f := newMatchSyncFixture(t)
	q := &memorySnapshot{}
	f.sync.Snapshots = q
	soon := time.Now().Add(time.Hour)
	match := syncMatch(f.event.ID, &soon)
	f.sync.Gateway = gatewayWithMatches(t, []competition.Match{match})
	f.sync.SynchronizeMatches(t.Context())
	later := soon.Add(time.Hour)
	match.ScheduledAt = &later
	match.PollScheduleObservedAt = &soon
	cat := f.sync.Catalog.(*fakeSyncCatalog)
	cat.matches[match.ID] = match
	f.sync.ApplyPendingMatches(t.Context())
	if !cat.matches[match.ID].ScheduledAt.Equal(later) || q.payload != nil || f.gateway.sent != 0 {
		t.Fatal("delayed snapshot changed schedule")
	}
}

type interruptedSession struct{}

func (interruptedSession) Execute(ctx context.Context, _ string, fn func(context.Context) error) (bool, error) {
	owner, cancel := context.WithCancel(ctx)
	defer cancel()
	return true, fn(context.WithValue(owner, sessionKey{}, cancel))
}

type sessionKey struct{}

func TestMatchWriteObservesSessionLoss(t *testing.T) {
	s := CompetitionSynchronization{Lock: interruptedSession{}}
	for _, wait := range []time.Duration{-1, 0, time.Second} {
		_, err := s.withMatchLock(t.Context(), "fixture", wait, time.Millisecond, func(ctx context.Context) error {
			cancel, ok := ctx.Value(sessionKey{}).(context.CancelFunc)
			if !ok {
				t.Fatal("session ownership lost")
			}
			cancel()
			return ctx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatal("write ignored session loss")
		}
	}
}

type snapshotFlags struct {
	*fakeSyncCatalog
	flags map[common.EventID]bool
}

func (c *snapshotFlags) SetMatchSnapshotIncomplete(_ context.Context, ids []common.EventID, incomplete bool) error {
	for _, id := range ids {
		c.flags[id] = incomplete
	}
	return nil
}
func TestPartialSnapshotAndRepeatedInterruption(t *testing.T) {
	f := newMatchSyncFixture(t)
	q := &memorySnapshot{}
	cat := &snapshotFlags{f.sync.Catalog.(*fakeSyncCatalog), map[common.EventID]bool{}}
	f.sync.Snapshots, f.sync.Catalog = q, cat
	other := topTierEvent("other")
	events := []competition.Event{f.event, other}
	ctx := t.Context()
	publish := func() {
		if err := f.sync.publishMatches(ctx, 1, time.Now(), events, []common.EventID{other.ID}, nil); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	f.sync.ApplyPendingMatches(ctx)
	if !cat.flags[other.ID] || cat.flags[f.event.ID] || q.payload != nil {
		t.Fatal("partial status lost")
	}
	publish()
	q.attempts = 3
	f.sync.ApplyPendingMatches(ctx)
	if !q.abandoned || !cat.flags[f.event.ID] || !cat.flags[other.ID] {
		t.Fatal("failed batch did not request refresh")
	}
}

func (m *memorySnapshot) SnapshotSchedule(context.Context, int64) (competition.SnapshotSchedule, error) {
	return m.schedule, nil
}
func (m *memorySnapshot) SaveSnapshotSchedule(_ context.Context, _ int64, state competition.SnapshotSchedule) error {
	m.schedule = state
	return nil
}

func TestMalformedSnapshotRecovery(t *testing.T) {
	f := newMatchSyncFixture(t)
	q := &memorySnapshot{payload: []byte("{")}
	cat := &snapshotFlags{f.sync.Catalog.(*fakeSyncCatalog), map[common.EventID]bool{}}
	f.sync.Snapshots, f.sync.Catalog = q, cat
	for range 3 {
		f.sync.ApplyPendingMatches(t.Context())
		if q.payload == nil || q.abandoned {
			t.Fatal("discarded before retry limit")
		}
	}
	f.sync.ApplyPendingMatches(t.Context())
	if !q.abandoned || q.payload != nil || !cat.flags[f.event.ID] {
		t.Fatal("failed to unblock producer and request refresh")
	}
	q = &memorySnapshot{payload: []byte(`{"Version":2}`), attempts: 4}
	f.sync.Snapshots = q
	f.sync.ApplyPendingMatches(t.Context())
	if q.abandoned || q.payload == nil {
		t.Fatal("older consumer discarded newer data")
	}
}
