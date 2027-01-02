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
func (m *memorySnapshot) CheckpointSnapshot(_ context.Context, _ int64, payload []byte) error {
	m.payload = payload
	m.attempts = 1
	return nil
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

type interruptionQueue struct {
	*memorySnapshot
	checkpoints int
}

func (q *interruptionQueue) CheckpointSnapshot(ctx context.Context, rev int64, data []byte) error {
	q.checkpoints++
	if q.checkpoints == 3 {
		return context.Canceled
	}
	return q.memorySnapshot.CheckpointSnapshot(ctx, rev, data)
}

type countedMatchWrites struct {
	*fakeSyncCatalog
	writes int
	clock  *mutableClock
}

func (c *countedMatchWrites) SaveMatch(ctx context.Context, m competition.Match) (competition.Match, error) {
	c.writes++
	c.clock.t = c.clock.t.Add(time.Second)
	return c.fakeSyncCatalog.SaveMatch(ctx, m)
}

func TestSnapshotResumeAfterInterruptedCheckpoint(t *testing.T) {
	f := newMatchSyncFixture(t)
	q := &interruptionQueue{memorySnapshot: &memorySnapshot{}}
	catalog := &countedMatchWrites{fakeSyncCatalog: f.sync.Catalog.(*fakeSyncCatalog), clock: &mutableClock{t: time.Now()}}
	f.sync.Clock = catalog.clock
	f.sync.Catalog, f.sync.Snapshots = catalog, q
	soon := time.Now().UTC().Add(time.Hour)
	matches := make([]competition.Match, 66)
	for i := range matches {
		matches[i] = syncMatch(f.event.ID, &soon)
	}
	if err := f.sync.publishMatches(t.Context(), 1, time.Now(), []competition.Event{f.event}, nil, matches); err != nil {
		t.Fatal(err)
	}
	f.sync.ApplyPendingMatches(t.Context())
	var batch matchSnapshot
	if err := json.Unmarshal(q.payload, &batch); err != nil || batch.Progress == nil || batch.Progress.Done != 32 || len(batch.Matches) != 66 || catalog.writes != 48 {
		t.Fatal("checkpoint missing", catalog.writes, err)
	}
	f.sync.Snapshots = &memorySnapshot{payload: q.payload}
	f.sync.ApplyPendingMatches(t.Context())
	if f.sync.Snapshots.(*memorySnapshot).payload != nil || catalog.writes != 82 || len(catalog.matches) != 66 || f.gateway.sent != 66 {
		t.Fatal("incorrect replay", catalog.writes, len(catalog.matches), f.gateway.sent)
	}
}

func TestSnapshotDoesNotCheckpointPastFailedMatch(t *testing.T) {
	f := newMatchSyncFixture(t)
	q := &memorySnapshot{fail: true}
	f.sync.Snapshots = q
	soon := time.Now().Add(time.Hour)
	matches := make([]competition.Match, 34)
	for i := range matches {
		matches[i] = syncMatch(f.event.ID, &soon)
	}
	catalog := &countedMatchWrites{fakeSyncCatalog: f.sync.Catalog.(*fakeSyncCatalog), clock: &mutableClock{t: time.Now()}}
	f.sync.Clock, f.sync.Catalog = catalog.clock, catalog
	catalog.failSaveMatchFor = &matches[17].ID
	if err := f.sync.publishMatches(t.Context(), 1, time.Now(), []competition.Event{f.event}, nil, matches); err != nil {
		t.Fatal(err)
	}
	f.sync.ApplyPendingMatches(t.Context())
	var batch matchSnapshot
	if err := json.Unmarshal(q.payload, &batch); err != nil || batch.Progress == nil || batch.Progress.Done != 16 {
		t.Fatal("failed match skipped", err)
	}
	catalog.failSaveMatchFor = nil
	q.fail = false
	f.sync.ApplyPendingMatches(t.Context())
	if q.payload != nil || f.gateway.sent != 34 {
		t.Fatal("missed or duplicated poll", f.gateway.sent)
	}
}

func TestSnapshotCheckpointRestoresEventWork(t *testing.T) {
	f := newMatchSyncFixture(t)
	q := &memorySnapshot{}
	f.sync.Snapshots = q
	soon := time.Now().UTC().Add(time.Hour)
	matches := []competition.Match{syncMatch(f.event.ID, &soon), syncMatch(f.event.ID, &soon)}
	batch := matchSnapshot{Version: 1, Started: soon.Add(-time.Hour), Events: []common.EventID{f.event.ID}, Matches: []snapshotMatch{snapshotOf(matches[0]), snapshotOf(matches[1])}}
	offers := map[common.EventID]struct{}{f.event.ID: {}}
	completions := map[common.EventID]competition.Event{f.event.ID: f.event}
	if err := f.sync.checkpointMatches(t.Context(), fetchedMatches{snapshot: &batch, revision: 1}, 1, matches[0].ID, offers, completions); err != nil {
		t.Fatal(err)
	}
	restored, err := f.sync.decodeSnapshot(t.Context(), q.payload, 1)
	if err != nil || !restored.Started.Equal(batch.Started) {
		t.Fatal("lost original observation", err)
	}
	clear(offers)
	clear(completions)
	b := fetchedMatches{snapshot: &restored, revision: 2}
	offset, err := f.sync.resumeSnapshot(t.Context(), b, matches, offers, completions)
	if err != nil || offset != 1 || len(offers) != 1 || completions[f.event.ID].ID != f.event.ID {
		t.Fatal("lost pending event work", err)
	}
	restored.Progress.Last = common.NewMatchID()
	if offset, err = f.sync.resumeSnapshot(t.Context(), b, matches, offers, completions); err != nil || offset != 0 {
		t.Fatal("skipped mismatched prefix", err)
	}
}
