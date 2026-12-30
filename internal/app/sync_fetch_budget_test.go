package app

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type matchBudgetProvider struct {
	fixedProvider
	match competition.Match
}

func (p *matchBudgetProvider) Matches(ctx context.Context, _ []competition.Event) ([]competition.Match, error) {
	<-ctx.Done()
	return []competition.Match{p.match}, &competition.PartialMatchFetchError{
		FailedEventIDs: []common.EventID{p.match.EventID},
		Cause:          ctx.Err(),
	}
}

func TestMatchSyncAppliesPartialResultsAfterFetchBudgetExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		event := topTierEvent("Partially fetched tournament")
		catalog := newFakeSyncCatalog()
		catalog.events[event.ID] = event
		match := competition.Match{ID: common.NewMatchID(), EventID: event.ID, Status: competition.MatchNotStarted}
		provider := &matchBudgetProvider{fixedProvider: fixedProvider{name: "PANDASCORE"}, match: match}
		syncer := newTestSync(t, &provider.fixedProvider, catalog, &fakeSyncSubs{activeEvents: []common.EventID{event.ID}}, &fakeSyncChats{}, &fakeSyncOutbox{})
		gateway, err := NewCompetitionProviderGateway([]competition.DataProvider{provider}, ProviderRoutingConfig{Order: []string{provider.name}}, nil, common.SystemUTCClock())
		if err != nil {
			t.Fatal(err)
		}
		syncer.Gateway = gateway

		syncer.SynchronizeMatches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("fetch exhausted the entire synchronization budget: %v", ctx.Err())
		}
		if _, saved := catalog.matches[match.ID]; !saved {
			t.Fatal("snapshot returned before fetch timeout was not saved")
		}
	})
}
