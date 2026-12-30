package app

import (
	"context"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type refreshCatalog struct {
	*liveCatalog
	urgent   []common.EventID
	capacity bool
	failed   error
	reads    int
}

func (c *refreshCatalog) LiveRefreshEvents(context.Context, []common.EventID, time.Time) ([]common.EventID, bool, error) {
	c.reads++
	return c.urgent, c.capacity, c.failed
}

func TestMatchRefreshKeepsRegularWorkAndColdSweeps(t *testing.T) {
	now := time.Now().UTC()
	playing, soon, later := topTierEvent("live"), topTierEvent("soon"), topTierEvent("later")
	events := []competition.Event{later, soon, playing}
	cat := &refreshCatalog{
		liveCatalog: &liveCatalog{fakeSyncCatalog: newFakeSyncCatalog(), unstarted: []competition.Match{scheduledMatch(later.ID, now.Add(8*time.Hour)), scheduledMatch(soon.ID, now.Add(20*time.Minute))}, live: []common.EventID{playing.ID}},
		urgent:      []common.EventID{playing.ID, common.NewEventID()}, capacity: true,
	}
	s := syncWithCatalog(t, cat, 30*time.Minute)
	s.MatchSyncInterval = 3 * time.Minute
	if s.MatchSyncTick() != 45*time.Second {
		t.Fatal("unexpected adaptive tick")
	}
	counts := make(map[common.EventID]int)
	for i := range 41 {
		s.Clock = common.FixedClock(now.Add(time.Duration(i) * s.MatchSyncTick()))
		batch, full := s.matchSyncBatch(t.Context(), events)
		if full != (i == 0 || i == 40) {
			t.Fatalf("full sweep at tick %d = %v", i, full)
		}
		for _, event := range batch {
			counts[event.ID]++
		}
		s.recordMatchSyncProgress(s.Clock.Now(), full, &matchSyncReport{}, nil)
	}
	if len(counts) != 3 || counts[playing.ID] != 41 || counts[soon.ID] != 11 || counts[later.ID] != 2 || cat.reads != 30 {
		t.Fatal("incorrect stage cadence")
	}
	if events[0].ID != later.ID || events[1].ID != soon.ID {
		t.Fatal("catalog order changed")
	}
	cat.capacity = false
	s.Clock = common.FixedClock(now.Add(31 * time.Minute))
	if batch, _ := s.matchSyncBatch(t.Context(), events); len(batch) > 0 {
		t.Fatal("extra calls with low quota")
	}
	cat.capacity = true
	cat.failed = context.DeadlineExceeded
	if batch, _ := s.matchSyncBatch(t.Context(), events); len(batch) > 0 {
		t.Fatal("extra call after database error")
	}
	cat.failed = nil
	s.matchSyncRetries = map[common.EventID]struct{}{later.ID: {}}
	if batch, _ := s.matchSyncBatch(t.Context(), events); len(batch) > 0 {
		t.Fatal("extra pass took retry slot")
	}
	s.Clock = common.FixedClock(now.Add(33 * time.Minute))
	if batch, _ := s.matchSyncBatch(t.Context(), events); !selectedIDs(batch)[later.ID] {
		t.Fatal("lost regular retry")
	}
	s.MatchSyncColdInterval = 0
	if s.MatchSyncTick() != s.MatchSyncInterval {
		t.Fatal("disabled split should preserve configured cadence")
	}
	s.MatchSyncColdInterval = time.Hour
	for _, d := range []time.Duration{time.Second, 42 * time.Second, 45 * time.Second, 46 * time.Second, 2 * time.Minute, 187 * time.Second} {
		s.MatchSyncInterval = d
		tick := s.MatchSyncTick()
		if tick <= 0 || tick > 45*time.Second || tick > d || d <= 45*time.Second && tick != d {
			t.Fatal("invalid tick")
		}
	}
}

func TestSharedRefreshCadenceAcrossThreeCollectors(t *testing.T) {
	now := time.Now().UTC()
	playing, soon, later := topTierEvent("live"), topTierEvent("soon"), topTierEvent("cold")
	events := []competition.Event{later, soon, playing}
	cat := &refreshCatalog{
		liveCatalog: &liveCatalog{fakeSyncCatalog: newFakeSyncCatalog(), unstarted: []competition.Match{scheduledMatch(later.ID, now.Add(8*time.Hour)), scheduledMatch(soon.ID, now.Add(20*time.Minute))}, live: []common.EventID{playing.ID}},
		urgent:      []common.EventID{playing.ID}, capacity: true,
	}
	q := &memorySnapshot{}
	var collectors [3]*CompetitionSynchronization
	counts := map[common.EventID]int{}
	for i := range 41 {
		idx := i % 3
		if collectors[idx] == nil || i == 22 {
			s := syncWithCatalog(t, cat, 30*time.Minute)
			s.MatchSyncInterval = 3 * time.Minute
			s.Snapshots = q
			collectors[idx] = s
		}
		s := collectors[idx]
		s.Clock = common.FixedClock(now.Add(time.Duration(i) * s.MatchSyncTick()))
		rev, err := s.beginScheduledSnapshot(t.Context())
		if err != nil || rev == 0 {
			t.Fatal("claim", err)
		}
		batch, full := s.matchSyncBatch(t.Context(), events)
		if full != (i == 0 || i == 40) {
			t.Fatalf("unexpected full sweep at %d", i)
		}
		for _, event := range batch {
			counts[event.ID]++
		}
		s.recordMatchSyncProgress(s.Clock.Now(), full, &matchSyncReport{}, nil)
		if err := s.saveSchedule(t.Context(), rev, false); err != nil {
			t.Fatal(err)
		}
	}
	if counts[playing.ID] != 41 || counts[soon.ID] != 11 || counts[later.ID] != 2 || cat.reads != 30 {
		t.Fatal("role changes increased requested event count")
	}
}
