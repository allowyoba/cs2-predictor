package main

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"cs2predictor/internal/adapter/apifyhltv"
	"cs2predictor/internal/adapter/grid"
	"cs2predictor/internal/adapter/liquipedia"
	"cs2predictor/internal/adapter/opendota"
	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/adapter/valvevrs"
	"cs2predictor/internal/app"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

// backgroundJob pairs a scheduled sync job's Dispatch method with the
// interval it should be ticked at — see runBackground in main.go.
type backgroundJob struct {
	// name labels this job's heartbeat gauge, so "the HLTV sync stopped
	// running" is answerable without reading logs.
	name     string
	interval time.Duration
	dispatch func(ctx context.Context)
}

// enrichmentBuild is everything run() needs from the optional enrichment
// providers: which sources are producing data (for /healthz and
// TeamMatchService) and which background jobs to register. Pulled out of
// run() itself because this is the one part of composition-root wiring
// with real decisions to get right (which slices to append to, whether to
// share a lock key) rather than a flat, linear list of constructor calls.
type enrichmentBuild struct {
	// StartupTasks run once when the process comes up, before the
	// schedulers settle into their intervals.
	StartupTasks     []func(ctx context.Context)
	Sources          []enrichment.Source
	TeamMatchSources []enrichment.Source
	Jobs             []backgroundJob
	// Intervals is how often each source is supposed to run. The status
	// screen needs it to say anything useful about a timestamp: "last
	// success three hours ago" is an outage for a feed polled every
	// fifteen minutes and perfectly normal for one fetched weekly, and a
	// screen that shows the timestamp without the expectation leaves that
	// judgement to whoever happens to remember the configuration.
	Intervals map[enrichment.Source]time.Duration
}

// buildEnrichment wires every optional, independently-toggleable
// enrichment provider (Valve VRS, HLTV/Apify, GRID, Liquipedia) against
// the shared EnrichmentRepository. None of this affects PandaScore's role
// as the sole source of truth for events/matches/results — it only ever
// adds cached, best-effort context to a poll.
// state is repo's sync-state port wrapped so provider outages reach the
// administrators (see app.ObservedSyncState); every job takes it instead of
// repo directly, which is what makes the alerting impossible to forget when
// a new provider is added.
func buildEnrichment(
	cfg app.EnrichmentConfig, repo *pg.EnrichmentRepository, state enrichment.SyncStateRepository,
	catalog competition.Catalog, subscriptions subscription.Repository, followFeed subscription.FeedRepository,
	httpClient *http.Client, clock common.Clock, lock common.ClusterLock, log *slog.Logger, observers ...*app.Metrics,
) enrichmentBuild {
	var metrics *app.Metrics
	if len(observers) > 0 {
		metrics = observers[0]
	}
	b := enrichmentBuild{Intervals: map[enrichment.Source]time.Duration{}}

	if cfg.ValveVRSEnabled {
		sync := &app.RankingSync{Metrics: metrics,
			Channel: "VALVE_GITHUB", ChannelState: repo,
			Source: enrichment.SourceValveVRS, Provider: valvevrs.NewProvider(valvevrs.DefaultConfig(), httpClient),
			Teams: repo, Rankings: repo, Identity: repo, State: state, Snapshots: repo, TeamLogos: repo,
			Lock: lock, Log: log,
		}
		b.Jobs = append(b.Jobs, backgroundJob{"valve-vrs", cfg.ValveVRSSyncInterval, sync.Dispatch})
	}

	// The two Apify jobs fetch HLTV and Valve rankings on the same weekly gate. The free
	// Valve job continues on its own schedule as a fallback.
	//
	// Give the paid Valve job its own LockKey so aligned ticks don't let the frequent free
	// job repeatedly win their shared-source lock.
	if cfg.HLTVEnabled {
		newSync := func(source enrichment.Source, providerConfig apifyhltv.Config, lockKey string) *app.RankingSync {
			providerConfig.MaxTeams = cfg.ApifyMaxTeams
			daily := providerConfig.RankingType == "valve"
			providerConfig.Daily = daily
			providerConfig.ConfirmApply = true
			if daily {
				providerConfig.MaxTeams = apifyhltv.MaxSupportedTeams
				providerConfig.MaxRunsPerPeriod = 1
			}
			// One gate per ranking mode, keyed the same way the provider
			// records its run — a gate shared across both modes can't tell
			// whose week is already done.
			gate := &app.ApifyRankingGate{Runs: repo, Key: providerConfig.RankingType, Clock: clock, Daily: daily, Catalog: catalog, Subscriptions: subscriptions, FollowFeed: followFeed}
			provider := apifyhltv.NewProvider(providerConfig, httpClient, repo, clock)
			if daily {
				provider.PeriodStart = gate.PeriodStart
			}
			return &app.RankingSync{Metrics: metrics,
				Channel: "APIFY", ChannelState: repo,
				Source: source, Provider: provider,
				Catalog: repo, Rosters: repo,
				Teams: repo, Rankings: repo, Identity: repo, State: state, Snapshots: repo, TeamLogos: repo,
				Gate:    gate,
				LockKey: lockKey, Lock: lock, Log: log,
			}
		}
		hltvSync := newSync(enrichment.SourceHLTV, apifyhltv.DefaultConfig(cfg.HLTVAPIToken), "")
		vrsApifySync := newSync(enrichment.SourceValveVRS, apifyhltv.DefaultValveConfig(cfg.HLTVAPIToken), "cs2predictor:ranking-sync:VALVE_VRS_APIFY")
		if cfg.ValveVRSEnabled {
			vrsApifySync.FallbackChannel = "VALVE_GITHUB"
			vrsApifySync.Fallback = valvevrs.NewProvider(valvevrs.DefaultConfig(), httpClient)
		}
		b.Jobs = append(b.Jobs,
			backgroundJob{"hltv-rankings", cfg.ApifyRankingCheckInterval, hltvSync.Dispatch},
			backgroundJob{"valve-vrs-apify", cfg.ApifyRankingCheckInterval, vrsApifySync.Dispatch},
		)
		// A run can finish while the bot is down — during the deploy that
		// restarts it, most of all. Reading that finished run costs
		// nothing, so it happens at startup rather than waiting for the
		// weekly window to come round again.
		b.StartupTasks = append(b.StartupTasks, func(ctx context.Context) {
			if err := repo.RecoverHLTVPublication(ctx); err != nil {
				log.WarnContext(ctx, "recover stored HLTV publication date", "error", err)
			}
			hltvSync.RefreshFromCache(ctx)
		}, vrsApifySync.RefreshFromCache)
	}

	// SourceValveVRS is registered once here, covering either or both of
	// the free and paid syncs above being the one(s) running —
	// team-matching against VALVE_VRS only needs at least one of them
	// producing data, not both.
	if cfg.ValveVRSEnabled || cfg.HLTVEnabled {
		b.Sources = append(b.Sources, enrichment.SourceValveVRS)
		b.TeamMatchSources = append(b.TeamMatchSources, enrichment.SourceValveVRS)
		// Whichever of the two runs; when both do, the free feed
		// is the faster one and is what the freshness should be read
		// against.
		b.Intervals[enrichment.SourceValveVRS] = cfg.ValveVRSSyncInterval
		if !cfg.ValveVRSEnabled {
			// The paid feed alone: how often its job is ticked says nothing
			// about how fresh its data can be, because ApifyRankingGate lets
			// at most one fetch per week through.
			b.Intervals[enrichment.SourceValveVRS] = 24 * time.Hour
		}
	}
	if cfg.HLTVEnabled {
		b.Sources = append(b.Sources, enrichment.SourceHLTV)
		b.TeamMatchSources = append(b.TeamMatchSources, enrichment.SourceHLTV)
		// Weekly, for the same reason — the check interval is how often the
		// gate is asked, not how often it opens. Reporting the tick here is
		// what showed a perfectly healthy HLTV as "overdue by 6 days".
		b.Intervals[enrichment.SourceHLTV] = app.ApifyRankingPeriod
	}

	if cfg.GRIDEnabled {
		gridProvider := grid.NewProvider(grid.DefaultConfig(cfg.GRIDAPIKey), httpClient)
		sync := &app.TeamStatsSync{
			TeamStats: gridProvider, MatchStats: gridProvider,
			Catalog: catalog, Subscriptions: subscriptions,
			Form: repo, H2H: repo, State: state, Lock: lock, Log: log,
		}
		b.Jobs = append(b.Jobs, backgroundJob{"grid", cfg.GRIDSyncInterval, sync.Dispatch})
		b.Sources = append(b.Sources, enrichment.SourceGRID)
		b.Intervals[enrichment.SourceGRID] = cfg.GRIDSyncInterval
	}

	if cfg.LiquipediaEnabled {
		sync := &app.TournamentMetadataSync{
			Provider: liquipedia.NewProvider(liquipedia.DefaultConfig(cfg.LiquipediaAPIKey), httpClient),
			Catalog:  catalog, Subscriptions: subscriptions,
			Metadata: repo, State: state, Lock: lock, Log: log,
		}
		b.Jobs = append(b.Jobs, backgroundJob{"liquipedia", cfg.LiquipediaSyncInterval, sync.Dispatch})
		b.Sources = append(b.Sources, enrichment.SourceLiquipedia)
		b.Intervals[enrichment.SourceLiquipedia] = cfg.LiquipediaSyncInterval
	}

	if cfg.OpenDotaEnabled {
		sync := &app.RankingSync{Metrics: metrics, Source: enrichment.SourceOpenDota, Provider: &opendota.Provider{BaseURL: "https://api.opendota.com/api", Client: httpClient, Clock: clock}, Teams: repo, Rankings: repo, Identity: repo, State: state, Snapshots: repo, TeamLogos: repo, Lock: lock, Log: log}
		b.Jobs = append(b.Jobs, backgroundJob{"opendota-rankings", 24 * time.Hour, sync.Dispatch})
		b.Sources = append(b.Sources, enrichment.SourceOpenDota)
		b.TeamMatchSources = append(b.TeamMatchSources, enrichment.SourceOpenDota)
		b.Intervals[enrichment.SourceOpenDota] = 24 * time.Hour
	}
	return b
}
