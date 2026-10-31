package app

import (
	"context"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

// RankingSyncGate decides whether a RankingSync's Dispatch should actually
// fetch on this tick — see RankingSync.Gate. Ticking more often than the
// gate allows is fine (and expected): the gate, not the schedule, decides
// when a paid source is worth calling.
type RankingSyncGate interface {
	ShouldRun(ctx context.Context, source enrichment.Source) (bool, error)
}

// apifyEndOfDayHour is how far into HLTV's own update day (Monday) this
// gate waits before treating that day's ranking as final — HLTV gives no
// exact publish time.
const apifyEndOfDayHour = 23 // UTC

// ApifyRankingPeriod is how often a source behind this gate can actually
// produce a new ranking, whatever interval its job is ticked at.
//
// It is exported because it is the only honest answer to "how fresh should
// this be?" for these sources, and the status screen needs that answer. The
// tick interval isn't it: this gate lets at most one fetch per calendar
// week through, so judging a weekly source against an hourly tick paints it
// red for six days out of every seven — which is exactly what it did.
const ApifyRankingPeriod = 7 * 24 * time.Hour

// ApifyRankingGate opens after Monday's end-of-day cutoff and stays open until this
// week's paid result has been collected. A failed tick can retry later in the week.
//
// Use ProviderRun to track completion, rather than SyncState: the paid Valve feed
// shares its Source with the free sync, whose success doesn't mean the paid job ran.
// The provider prevents duplicate paid runs while work is pending or already complete.
type ApifyRankingGate struct {
	Runs enrichment.ProviderRunRepository
	// Key is the actor's ranking mode ("hltv"/"valve"), matching the Key
	// the provider records its run under.
	FollowFeed    subscription.FeedRepository
	Daily         bool
	Catalog       competition.Catalog
	Subscriptions subscription.Repository
	Key           string
	Clock         common.Clock
}

func (g *ApifyRankingGate) ShouldRun(ctx context.Context, source enrichment.Source) (bool, error) {
	now := g.Clock.Now().UTC()
	weekStart := common.StartOfWeekUTC(now)
	if g.Daily {
		weekStart = now.Truncate(24 * time.Hour)
	}
	run, err := g.Runs.Run(ctx, source, g.Key)
	if err != nil {
		return false, err
	}
	if run != nil && run.Status == enrichment.RunStatusCollected && !run.PeriodStart.Before(weekStart) {
		return false, nil // this week's ranking is already in
	}
	if !g.Daily {
		return !now.Before(weekStart.Add(apifyEndOfDayHour * time.Hour)), nil
	}
	if run != nil && run.RunID != "" && run.Status != enrichment.RunStatusCollected {
		return true, nil
	}
	return g.activeTournament(ctx, now)
}

func (g *ApifyRankingGate) eventIDs(ctx context.Context) ([]common.EventID, error) {
	ids, err := g.Subscriptions.ActiveEventIDs(ctx)
	if err != nil {
		return nil, err
	}
	if g.FollowFeed != nil {
		followed, err := g.FollowFeed.CandidateEventIDs(ctx)
		if err != nil {
			return nil, err
		}
		seen := map[common.EventID]bool{}
		for _, id := range ids {
			seen[id] = true
		}
		for _, id := range followed {
			if !seen[id] {
				ids = append(ids, id)
				seen[id] = true
			}
		}
	}
	return ids, nil
}

func (g *ApifyRankingGate) activeTournament(ctx context.Context, now time.Time) (bool, error) {
	ids, err := g.eventIDs(ctx)
	if err != nil {
		return false, err
	}
	events, err := g.Catalog.FindEvents(ctx, ids)
	if err != nil {
		return false, err
	}
	for _, event := range events {
		if event.Game != competition.GameCS2 || !event.IsSubscribable(now) || (event.EndsAt != nil && !event.EndsAt.After(now)) {
			continue
		}
		if event.Status == competition.EventRunning || (event.StartsAt != nil && !event.StartsAt.After(now.Add(24*time.Hour))) {
			return true, nil
		}
	}
	return false, nil
}
