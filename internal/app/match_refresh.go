package app

import (
	"context"
	"slices"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type liveRefreshCatalog interface {
	LiveRefreshEvents(ctx context.Context, ids []common.EventID, now time.Time) ([]common.EventID, bool, error)
}

// Shorter ticks only cover published predictions close to kickoff or still in play.
func (s *CompetitionSynchronization) MatchSyncTick() time.Duration {
	const target = 45 * time.Second
	delay := s.MatchSyncInterval
	if delay <= target || s.MatchSyncColdInterval <= 0 {
		return delay
	}
	if _, ok := s.Catalog.(liveRefreshCatalog); !ok {
		return delay
	}
	steps := 1 + (delay-1)/target
	return (delay-1)/steps + 1
}

func (s *CompetitionSynchronization) matchSyncBatch(ctx context.Context, events []competition.Event) ([]competition.Event, bool) {
	now := s.Clock.Now()
	catalog, ok := s.Catalog.(liveRefreshCatalog)
	elapsed := now.Sub(s.lastRegularMatchSync)
	if !ok || s.MatchSyncColdInterval <= 0 || s.lastRegularMatchSync.IsZero() || elapsed < 0 || elapsed >= s.MatchSyncInterval {
		s.lastRegularMatchSync = now
		return s.selectEventsToSync(ctx, events)
	}
	// Preserve failed snapshot retries for the next regular pass.
	if len(s.matchSyncRetries) > 0 || s.fullMatchSyncTimedOut {
		return nil, false
	}
	return s.liveMatchBatch(ctx, events, catalog, now), false
}

func (s *CompetitionSynchronization) liveMatchBatch(ctx context.Context, events []competition.Event, catalog liveRefreshCatalog, now time.Time) []competition.Event {
	start := time.Now()
	ids := make([]common.EventID, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	live, capacity, err := catalog.LiveRefreshEvents(ctx, ids, now)
	result := "success"
	switch {
	case err != nil:
		result = "error"
	case !capacity:
		result = "skipped"
	case len(live) == 0:
		result = "empty"
	}
	s.Metrics.RecordBusiness("match_refresh_extra", result, time.Since(start), len(live))
	if err != nil || !capacity || len(live) == 0 {
		return nil
	}
	wanted := make(map[common.EventID]bool, len(live))
	for _, id := range live {
		wanted[id] = true
	}
	return slices.DeleteFunc(slices.Clone(events), func(event competition.Event) bool { return !wanted[event.ID] })
}
