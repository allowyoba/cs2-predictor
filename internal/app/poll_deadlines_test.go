package app

import (
	"context"
	"testing"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

type lockByName map[string]bool

func (l lockByName) Execute(ctx context.Context, name string, work func(context.Context) error) (bool, error) {
	if l[name] {
		return false, nil
	}
	l[name] = true
	defer delete(l, name)
	return true, work(ctx)
}

type deadlineCheckFixture struct {
	catalog   *fakeSyncCatalog
	check     competition.MatchDeadlineCheck
	result    competition.Match
	completed *bool
}

func (f deadlineCheckFixture) PollDeadlineCheckPending(context.Context, time.Time, time.Time) (bool, error) {
	return true, nil
}

func (f deadlineCheckFixture) PollDeadlineCurrent(_ context.Context, check competition.MatchDeadlineCheck, _ time.Time) (bool, error) {
	m := f.catalog.matches[check.MatchID]
	return m.Status == competition.MatchNotStarted && m.ScheduledAt != nil && m.ScheduledAt.Equal(check.Deadline), nil
}

func (f deadlineCheckFixture) ClaimPollDeadlineChecks(context.Context, time.Time, time.Time, int) ([]competition.MatchDeadlineCheck, error) {
	return []competition.MatchDeadlineCheck{f.check}, nil
}

func (f deadlineCheckFixture) CompletePollDeadlineCheck(context.Context, common.MatchID, time.Time) error {
	*f.completed = true
	return nil
}

func (f deadlineCheckFixture) NotePollScheduleObserved(_ context.Context, id common.MatchID, at time.Time) error {
	match := f.catalog.matches[id]
	match.PollScheduleObservedAt = &at
	f.catalog.matches[id] = match
	return nil
}

func (f deadlineCheckFixture) MatchForDeadline(context.Context, competition.GameCode, string) (competition.Match, error) {
	return f.result, nil
}

type matchFetchFixture struct {
	fixedProvider
	onFetch func(context.Context)
}

func (f *matchFetchFixture) Matches(ctx context.Context, events []competition.Event) ([]competition.Match, error) {
	f.onFetch(ctx)
	return f.fixedProvider.Matches(ctx, events)
}

func TestPollDeadlineCheckDuringBulkFetchPreservesNewerSchedule(t *testing.T) {
	fx := newMatchSyncFixture(t)
	now := time.Now()
	clock := &mutableClock{t: now}
	fx.sync.Clock = clock
	fx.sync.Lock = lockByName{}
	catalog := fx.sync.Catalog.(*fakeSyncCatalog)
	oldStart, newStart := now.Add(15*time.Second), now.Add(time.Hour)
	old := scheduledMatch(fx.event.ID, oldStart)
	old.ExternalID = "match"
	catalog.matches[old.ID] = old

	newer := old
	newer.ScheduledAt = &newStart
	completed := false
	deadline := deadlineCheckFixture{
		catalog:   catalog,
		check:     competition.MatchDeadlineCheck{MatchID: old.ID, EventID: old.EventID, ExternalID: old.ExternalID, Deadline: oldStart},
		result:    newer,
		completed: &completed,
	}
	fx.sync.DeadlineChecks, fx.sync.DeadlineProvider = deadline, deadline
	provider := &matchFetchFixture{
		fixedProvider: fixedProvider{name: "PANDASCORE", matches: []competition.Match{old}},
		onFetch: func(ctx context.Context) {
			clock.t = now.Add(time.Second)
			fx.sync.CheckPollDeadlines(ctx)
			if stored := catalog.matches[old.ID]; !stored.ScheduledAt.Equal(newStart) {
				t.Fatalf("deadline check could not apply during bulk fetch: %+v", stored)
			}
		},
	}
	gateway, err := NewCompetitionProviderGateway([]competition.DataProvider{provider}, ProviderRoutingConfig{Order: []string{provider.name}}, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	fx.sync.Gateway = gateway
	fx.sync.SynchronizeMatches(context.Background())

	if stored := catalog.matches[old.ID]; !stored.ScheduledAt.Equal(newStart) || !completed {
		t.Fatalf("new deadline was not retained and marked complete: %+v, completed=%v", stored, completed)
	}
}
