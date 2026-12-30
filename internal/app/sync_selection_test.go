package app

import (
	"context"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// Every subscribed tournament used to be asked about on every run, which
// meant a provider request budget spent mostly on matches nobody could be
// watching — a Saturday final re-fetched every three minutes since
// Wednesday. These cover which tournaments a run asks about, and
// the far more important question of which ones it must never skip.

// liveCatalog is a fakeSyncCatalog that can also answer "which of these
// have a match in play", like the real repository does.
type liveCatalog struct {
	*fakeSyncCatalog
	unstarted []competition.Match
	live      []common.EventID
}

func (c *liveCatalog) FindUnstartedMatchesForEvents(context.Context, []common.EventID) ([]competition.Match, error) {
	return c.unstarted, nil
}
func (c *liveCatalog) EventsWithLiveMatches(context.Context, []common.EventID) ([]common.EventID, error) {
	return c.live, nil
}

func syncWithCatalog(t *testing.T, catalog competition.Catalog, cold time.Duration) *CompetitionSynchronization {
	t.Helper()
	sync := newTestSync(t, &fixedProvider{name: "PANDASCORE"}, newFakeSyncCatalog(), &fakeSyncSubs{}, &fakeSyncChats{}, &fakeSyncOutbox{})
	sync.Catalog = catalog
	sync.MatchSyncColdInterval = cold
	return sync
}

func scheduledMatch(eventID common.EventID, at time.Time) competition.Match {
	return competition.Match{ID: common.NewMatchID(), EventID: eventID, Status: competition.MatchNotStarted, ScheduledAt: &at}
}

// selectedIDs names which events a run would ask the provider about.
func selectedIDs(events []competition.Event) map[common.EventID]bool {
	out := map[common.EventID]bool{}
	for _, e := range events {
		out[e.ID] = true
	}
	return out
}

func TestSelectEventsToSync_AsksOnlyAboutTournamentsWithSomethingHappening(t *testing.T) {
	now := time.Now()
	soon := topTierEvent("Starting soon")
	soon.Status = competition.EventRunning
	later := topTierEvent("Next weekend")
	later.Status = competition.EventUpcoming
	playing := topTierEvent("Being played")
	playing.Status = competition.EventRunning

	catalog := &liveCatalog{
		fakeSyncCatalog: newFakeSyncCatalog(),
		unstarted: []competition.Match{
			scheduledMatch(soon.ID, now.Add(20*time.Minute)),
			scheduledMatch(later.ID, now.Add(72*time.Hour)),
			scheduledMatch(playing.ID, now.Add(48*time.Hour)),
		},
		live: []common.EventID{playing.ID},
	}
	sync := syncWithCatalog(t, catalog, time.Hour)
	sync.lastFullMatchSync = sync.Clock.Now()

	events, _ := sync.selectEventsToSync(context.Background(), []competition.Event{soon, later, playing})
	selected := selectedIDs(events)

	if !selected[soon.ID] {
		t.Fatal("a match starting within the hour must be polled at the full rate")
	}
	if !selected[playing.ID] {
		t.Fatal("a tournament with a match in play must be polled at the full rate")
	}
	if selected[later.ID] {
		t.Fatal("a match three days out cannot change in a way anybody notices this minute")
	}
}

// A tournament nothing is known about yet is what creates the polls, so it
// is never the thing that gets skipped.
func TestSelectEventsToSync_AlwaysAsksAboutATournamentItHasNoMatchesFor(t *testing.T) {
	fresh := topTierEvent("Just subscribed")
	catalog := &liveCatalog{fakeSyncCatalog: newFakeSyncCatalog()}
	sync := syncWithCatalog(t, catalog, time.Hour)
	sync.lastFullMatchSync = sync.Clock.Now()

	events, _ := sync.selectEventsToSync(context.Background(), []competition.Event{fresh})
	selected := selectedIDs(events)

	if !selected[fresh.ID] {
		t.Fatal("with no local matches there is nothing to decide from — it has to be fetched")
	}
}

// The slow lane still sweeps everything, or a schedule that moved days
// ahead would never be noticed.
func TestSelectEventsToSync_SweepsEverythingOnTheColdTimer(t *testing.T) {
	now := time.Now()
	later := topTierEvent("Next weekend")
	catalog := &liveCatalog{
		fakeSyncCatalog: newFakeSyncCatalog(),
		unstarted:       []competition.Match{scheduledMatch(later.ID, now.Add(72*time.Hour))},
	}
	sync := syncWithCatalog(t, catalog, time.Hour)

	// The very first run of a process is a full sweep...
	if events, full := sync.selectEventsToSync(context.Background(), []competition.Event{later}); len(events) != 1 || !full {
		t.Fatal("the first run must fetch everything")
	}
	// ...the next one isn't...
	sync.lastFullMatchSync = sync.Clock.Now()
	if events, full := sync.selectEventsToSync(context.Background(), []competition.Event{later}); len(events) != 0 || full {
		t.Fatal("expected the quiet tournament to be skipped between sweeps")
	}
	// ...and once the timer comes round, everything is swept again.
	sync.lastFullMatchSync = now.Add(-2 * time.Hour)
	if events, full := sync.selectEventsToSync(context.Background(), []competition.Event{later}); len(events) != 1 || !full {
		t.Fatal("expected the cold sweep to fetch everything again")
	}
}

// Turning the split off has to restore exactly the old behaviour, which is
// what a deployment falls back to if any of this misbehaves.
func TestSelectEventsToSync_FetchesEverythingWhenTheSplitIsDisabled(t *testing.T) {
	quiet := topTierEvent("Next weekend")
	catalog := &liveCatalog{
		fakeSyncCatalog: newFakeSyncCatalog(),
		unstarted:       []competition.Match{scheduledMatch(quiet.ID, time.Now().Add(72*time.Hour))},
	}
	sync := syncWithCatalog(t, catalog, 0)

	for i := 0; i < 3; i++ {
		if events, full := sync.selectEventsToSync(context.Background(), []competition.Event{quiet}); len(events) != 1 || !full {
			t.Fatal("with the split disabled every run fetches every tournament")
		}
	}
}

// FindPlayableMatchesForEvents widens the same fixture by one status; the
// tests here only ever seed unstarted matches, so it answers the same way.
func (c *liveCatalog) FindPlayableMatchesForEvents(ctx context.Context, ids []common.EventID) ([]competition.Match, error) {
	return c.FindUnstartedMatchesForEvents(ctx, ids)
}

func TestSynchronizeMatchesRetriesFullSweepAfterFailure(t *testing.T) {
	for _, failure := range []string{"provider", "persistence"} {
		t.Run(failure, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			event := topTierEvent("Cold tournament")
			base := newFakeSyncCatalog()
			base.events[event.ID] = event
			match := competition.Match{ID: common.NewMatchID(), EventID: event.ID, Status: competition.MatchNotStarted}
			provider := &fixedProvider{name: "PANDASCORE", matches: []competition.Match{match}}
			sync := newTestSync(t, provider, base, &fakeSyncSubs{activeEvents: []common.EventID{event.ID}}, &fakeSyncChats{}, &fakeSyncOutbox{})
			sync.Catalog = &liveCatalog{fakeSyncCatalog: base, unstarted: []competition.Match{scheduledMatch(event.ID, now.Add(72*time.Hour))}}
			sync.MatchSyncColdInterval = time.Hour
			sync.Clock = common.FixedClock(now)

			if failure == "provider" {
				provider.fail = true
			} else {
				base.failSaveMatchFor = &match.ID
			}
			sync.SynchronizeMatches(ctx)
			if provider.matchCalls != 1 {
				t.Fatalf("initial sweep calls=%d", provider.matchCalls)
			}
			if failure == "provider" && !sync.lastFullMatchSync.IsZero() {
				t.Fatalf("failed fetch advanced the full sweep timestamp: %v", sync.lastFullMatchSync)
			}
			if failure == "persistence" {
				other := topTierEvent("Healthy cold tournament")
				sync.Catalog.(*liveCatalog).unstarted = append(sync.Catalog.(*liveCatalog).unstarted, scheduledMatch(other.ID, now.Add(72*time.Hour)))
				selected, full := sync.selectEventsToSync(ctx, []competition.Event{event, other})
				if full || len(selected) != 1 || selected[0].ID != event.ID {
					t.Fatalf("expected only the event with a local failure to be retried, got full=%v, events=%v", full, selected)
				}
			}
			provider.fail = false
			base.failSaveMatchFor = nil
			sync.SynchronizeMatches(ctx)
			if provider.matchCalls != 2 || !sync.lastFullMatchSync.Equal(now) {
				t.Fatalf("full sweep was not retried: calls=%d, timestamp=%v", provider.matchCalls, sync.lastFullMatchSync)
			}
			sync.SynchronizeMatches(ctx)
			if provider.matchCalls != 2 {
				t.Fatalf("cold event was fetched after a successful sweep: calls=%d", provider.matchCalls)
			}
		})
	}
}

func TestSynchronizeMatchesRetriesOnlyEventsFromFailedProviderBatches(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	healthy, broken := topTierEvent("Healthy tournament"), topTierEvent("Broken tournament")
	base := newFakeSyncCatalog()
	base.events[healthy.ID], base.events[broken.ID] = healthy, broken
	provider := &fixedProvider{
		name: "PANDASCORE",
		matchErr: &competition.PartialMatchFetchError{
			FailedEventIDs: []common.EventID{broken.ID},
			Cause:          context.DeadlineExceeded,
		},
	}
	sync := newTestSync(t, provider, base, &fakeSyncSubs{activeEvents: []common.EventID{healthy.ID, broken.ID}}, &fakeSyncChats{}, &fakeSyncOutbox{})
	sync.Catalog = &liveCatalog{fakeSyncCatalog: base, unstarted: []competition.Match{
		scheduledMatch(healthy.ID, now.Add(72*time.Hour)),
		scheduledMatch(broken.ID, now.Add(72*time.Hour)),
	}}
	sync.MatchSyncColdInterval = time.Hour
	sync.Clock = common.FixedClock(now)

	// A completed batch can legitimately contain no matches.
	sync.SynchronizeMatches(ctx)
	selected, full := sync.selectEventsToSync(ctx, []competition.Event{healthy, broken})
	if full || len(selected) != 1 || selected[0].ID != broken.ID {
		t.Fatalf("expected only failed event to be retried: full=%v, selected=%v", full, selected)
	}
	provider.matchErr = nil
	sync.SynchronizeMatches(ctx)
	selected, full = sync.selectEventsToSync(ctx, []competition.Event{healthy, broken})
	if full || len(selected) != 0 || provider.matchCalls != 2 {
		t.Fatalf("retry was not cleared: full=%v, selected=%v, calls=%d", full, selected, provider.matchCalls)
	}
}

func TestFullMatchSyncTimeoutGivesHotEventsOneRun(t *testing.T) {
	now := time.Now()
	hot, cold := topTierEvent("In play"), topTierEvent("Next weekend")
	base := newFakeSyncCatalog()
	base.events[hot.ID], base.events[cold.ID] = hot, cold
	provider := &fixedProvider{name: "PANDASCORE", matches: []competition.Match{{ID: common.NewMatchID(), EventID: hot.ID}}}
	syncer := newTestSync(t, provider, base, &fakeSyncSubs{activeEvents: []common.EventID{hot.ID, cold.ID}}, &fakeSyncChats{}, &fakeSyncOutbox{})
	syncer.Catalog = &liveCatalog{fakeSyncCatalog: base, unstarted: []competition.Match{
		scheduledMatch(hot.ID, now),
		scheduledMatch(cold.ID, now.Add(72*time.Hour)),
	}}
	syncer.MatchSyncColdInterval = time.Hour
	syncer.Clock = common.FixedClock(now)

	expired, cancel := context.WithDeadline(context.Background(), now.Add(-time.Second))
	defer cancel()
	syncer.SynchronizeMatches(expired)
	if !syncer.lastFullMatchSync.IsZero() {
		t.Fatal("timed-out sweep must stay due")
	}

	events := []competition.Event{hot, cold}
	next, full := syncer.selectEventsToSync(context.Background(), events)
	if full || len(next) != 1 || next[0].ID != hot.ID {
		t.Fatalf("expected a hot-only pass after timeout: full=%v, events=%v", full, next)
	}
	next, full = syncer.selectEventsToSync(context.Background(), events)
	if !full || len(next) != 2 {
		t.Fatalf("expected the full sweep to remain due: full=%v, events=%v", full, next)
	}
}

type cancelOnMatchWriteCatalog struct {
	*liveCatalog
	cancel context.CancelFunc
}

func (c *cancelOnMatchWriteCatalog) SaveMatch(ctx context.Context, match competition.Match) (competition.Match, error) {
	c.cancel()
	return c.fakeSyncCatalog.SaveMatch(ctx, match)
}

func TestInterruptedMatchSyncKeepsFailedEventsForNextPass(t *testing.T) {
	now := time.Now()
	applyFailed, fetchFailed, healthy := topTierEvent("Write failed"), topTierEvent("Fetch failed"), topTierEvent("Healthy")
	events := []competition.Event{applyFailed, fetchFailed, healthy}
	base := newFakeSyncCatalog()
	var ids []common.EventID
	var scheduled []competition.Match
	for _, event := range events {
		base.events[event.ID] = event
		ids = append(ids, event.ID)
		scheduled = append(scheduled, scheduledMatch(event.ID, now.Add(72*time.Hour)))
	}
	match := competition.Match{ID: common.NewMatchID(), EventID: applyFailed.ID}
	base.failSaveMatchFor = &match.ID
	provider := &fixedProvider{
		name: "PANDASCORE", matches: []competition.Match{match, {ID: common.NewMatchID(), EventID: healthy.ID}},
		matchErr: &competition.PartialMatchFetchError{
			FailedEventIDs: []common.EventID{fetchFailed.ID},
			Cause:          context.DeadlineExceeded,
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	syncer := newTestSync(t, provider, base, &fakeSyncSubs{activeEvents: ids}, &fakeSyncChats{}, &fakeSyncOutbox{})
	syncer.Catalog = &cancelOnMatchWriteCatalog{liveCatalog: &liveCatalog{fakeSyncCatalog: base, unstarted: scheduled}, cancel: cancel}
	syncer.Clock = common.FixedClock(now)
	syncer.MatchSyncColdInterval = time.Hour
	syncer.SynchronizeMatches(ctx)
	if !syncer.lastFullMatchSync.IsZero() {
		t.Fatal("interrupted sweep must stay due")
	}

	syncer.fullMatchSyncTimedOut = true
	selected, full := syncer.selectEventsToSync(context.Background(), events)
	if full || len(selected) != 2 || selected[0].ID != applyFailed.ID || selected[1].ID != fetchFailed.ID {
		t.Fatalf("expected both failed tournaments on the next focused pass: full=%v, events=%v", full, selected)
	}
}
