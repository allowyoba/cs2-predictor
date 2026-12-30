package app

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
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

// ApifyRankingPeriod is the weekly HLTV refresh period, independent of job ticks.
const ApifyRankingPeriod = 7 * 24 * time.Hour

// ApifyRankingGate schedules weekly HLTV and daily/weekly Valve runs.
// ProviderRun keeps paid work independent of the free feed sharing its Source.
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
	period := common.StartOfWeekUTC(now)
	run, err := g.Runs.Run(ctx, source, g.Key)
	if err != nil {
		return false, err
	}
	if run != nil && run.Status == enrichment.RunStatusAwaitingApply {
		return true, nil
	}
	if g.Daily {
		// Always finish an already paid run, including after a tournament ends.
		if run != nil && run.RunID != "" && run.Status != enrichment.RunStatusCollected {
			return true, nil
		}
		period, err = g.PeriodStart(ctx, now)
		if err != nil {
			return false, err
		}
	}
	if run != nil && run.Status == enrichment.RunStatusCollected && !run.PeriodStart.Before(period) {
		return false, nil
	}
	return g.Daily || !now.Before(period.Add(apifyEndOfDayHour*time.Hour)), nil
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

// PeriodStart also sets the provider's adoption window and paid-run budget.
func (g *ApifyRankingGate) PeriodStart(ctx context.Context, now time.Time) (time.Time, error) {
	period := common.StartOfWeekUTC(now.UTC())
	if !g.Daily {
		return period, nil
	}
	active, err := g.activeTournament(ctx, now.UTC())
	if err != nil {
		return time.Time{}, err
	}
	if active {
		period = now.UTC().Truncate(24 * time.Hour)
	}
	return period, nil
}
