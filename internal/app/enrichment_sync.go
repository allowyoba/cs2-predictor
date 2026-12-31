package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

// RankingSync fetches one named ranking feed (Valve VRS, HLTV, ...),
// resolves each team against the local catalog via the shared identity-
// matching pipeline (internal/domain/enrichment/identity.go), and caches
// the result: a standalone scheduled job with its own interval, lock and
// logging, separate from CompetitionSynchronization's jobs. One instance
// per Source — the matching logic itself has nothing source-specific about
// it, so Valve VRS and HLTV are wired identically, just pointed at
// different providers. A failure here (the feed unreachable, malformed
// data, ...) is always best-effort: logged and recorded for /healthz,
// never propagated as a hard error that could affect anything else.
type RankingSync struct {
	Channel         string
	FallbackChannel string
	ChannelState    interface {
		RecordRankingChannel(context.Context, enrichment.Source, string, *time.Time, string) error
		UseRankingChannel(context.Context, enrichment.Source, string, *time.Time) error
	}
	Metrics *Metrics
	// Source names which enrichment.Source this instance maintains — used
	// throughout as the identity/ranking lookup key, and folded into this
	// job's cluster-lock name and log lines so two sources' jobs never
	// contend with each other and their logs stay distinguishable.
	Catalog  enrichment.RankingCatalog
	Rosters  enrichment.RankingRosters
	Source   enrichment.Source
	Provider enrichment.RankingProvider
	Fallback enrichment.RankingProvider
	Teams    enrichment.TeamLister
	// TeamLogos stores the crest this feed publishes alongside each team.
	// Optional: a deployment without it keeps whatever logo the
	// match provider supplied.
	TeamLogos enrichment.TeamLogoWriter
	Rankings  enrichment.RankingRepository
	Identity  enrichment.IdentityRepository
	State     enrichment.SyncStateRepository
	Snapshots enrichment.SnapshotRepository
	Lock      common.ClusterLock
	// LockKey gives a job its own cluster lock when multiple schedules write the same
	// Source. Otherwise aligned ticks can let the frequent free job repeatedly crowd out
	// the paid one.
	//
	// Each job still serializes its own runs; per-team UPSERTs handle writes to the shared
	// source.
	LockKey string
	// Gate, if set, is consulted at the start of every Dispatch: a false
	// result skips this tick's fetch entirely (no provider call, no
	// snapshot/ranking writes, no success/failure recorded) without it
	// being treated as an error. Nil always runs — the free/frequent
	// sources (valvevrs) leave this nil and keep their
	// existing "every tick fetches" behavior; only the paid Apify-backed
	// sources set one (see ApifyRankingGate).
	Gate RankingSyncGate
	Log  *slog.Logger
}

func (s *RankingSync) lockKey() string {
	if s.LockKey != "" {
		return s.LockKey
	}
	return "cs2predictor:ranking-sync:" + string(s.Source)
}

func (s *RankingSync) Dispatch(ctx context.Context) {
	guardedDispatch(ctx, s.Lock, s.lockKey(), s.Log, "ranking sync ("+string(s.Source)+")", func(ctx context.Context) {
		if s.Gate != nil {
			ok, gateErr := s.Gate.ShouldRun(ctx, s.Source)
			if gateErr != nil {
				// Recorded, not just logged: a gate that fails forever
				// (e.g. its own dependency is down) must show up in
				// /provider_status and /healthz/ready the same way any
				// other persistent sync failure does, rather than quietly
				// reporting the source as healthy while it never fetches.
				s.recordFailure(ctx, fmt.Errorf("gate check failed: %w", gateErr))
				return
			}
			if !ok {
				s.observe("gate_skipped")
				return
			}
		}
		s.sync(ctx)
	})
}

func (s *RankingSync) sync(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	provider := s.Provider
	ranked, err := provider.FetchRankings(ctx)
	if ctx.Err() != nil {
		return
	}
	s.recordChannel(ctx, s.Channel, ranked, err)
	used := s.Channel
	if errors.Is(err, enrichment.ErrFetchPending) {
		// The provider started (or is still waiting on) a remote job it
		// will collect on a later tick. Neither a success nor a failure:
		// recording either would make a provider that simply takes minutes
		// look healthy-but-stale or outright broken in /provider_status.
		s.observe("pending")
		s.Log.Info("ranking sync waiting on the provider's remote job", "source", s.Source)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil && s.Fallback != nil {
		s.Log.WarnContext(ctx, "ranking primary failed, fetching fallback", "source", s.Source, "reason", common.OperationalFailure(err))
		var fallbackErr error
		provider = s.Fallback
		ranked, fallbackErr = provider.FetchRankings(ctx)
		if ctx.Err() != nil {
			return
		}
		s.recordChannel(ctx, s.FallbackChannel, ranked, fallbackErr)
		used = s.FallbackChannel
		if fallbackErr != nil {
			err = fmt.Errorf("primary: %v; fallback: %w", err, fallbackErr)
		} else {
			err = nil
		}
	}
	if err != nil {
		s.recordFailure(ctx, err)
		return
	}

	if !s.apply(ctx, ranked, "rankings synchronized") {
		return
	}
	if len(ranked) > 0 {
		s.useChannel(ctx, used, ranked)
	}
	if confirmer, ok := provider.(interface{ ConfirmRankingsApplied(context.Context) error }); ok {
		if err := confirmer.ConfirmRankingsApplied(ctx); err != nil {
			s.recordFailure(ctx, fmt.Errorf("confirm ranking application: %w", err))
		}
	}
}

// apply caches the feed, matches it against the local catalog and records
// the success. Shared by the scheduled sync and the startup refresh so both
// leave the database in exactly the same state.
func (s *RankingSync) apply(ctx context.Context, ranked []enrichment.RankedTeam, logMessage string) bool {
	// Cached regardless of match outcome, ahead of the matching loop below
	// — this is the raw material app.TeamMatchService searches against
	// when a team with no ranking of its own shows up in a new poll, so it
	// needs the full feed, not just the teams that happened to match here.
	if ctx.Err() != nil {
		return false
	}
	if s.Snapshots != nil {
		if err := s.Snapshots.SaveSnapshot(ctx, ranked); err != nil {
			s.Log.Error("ranking snapshot save failed", "source", s.Source, "reason", common.OperationalFailure(err))
		}
	}

	if ctx.Err() != nil {
		return false
	}
	candidates, err := s.buildCandidates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.recordFailure(ctx, err)
		}
		return false
	}

	matched, unmatched, failed := s.writeRankings(ctx, candidates, ranked)
	if ctx.Err() != nil {
		return false
	}
	s.observeItems(len(ranked), matched, unmatched, failed)
	if failed > 0 {
		s.recordFailure(ctx, fmt.Errorf("failed to save %d ranking rows", failed))
		return false
	}
	if err := s.State.RecordSuccess(ctx, s.Source); err != nil {
		s.Log.Error("ranking sync state record-success failed", "source", s.Source, "reason", common.OperationalFailure(err))
		s.observe("state_error")
		return false
	}
	s.observe("success")
	s.observeSuccessTime()
	s.Log.Info(logMessage, "source", s.Source, "fetched", len(ranked), "matched", matched, "unmatched", unmatched)
	return true
}

// saveAppearance stores the crest and the country this feed published for
// a team.
//
// Best effort: a missing crest or flag is a cosmetic loss in one surface,
// and failing the ranking sync over it would cost the rankings themselves.
//
// The country arrives as a name and leaves as a code; a country nothing
// recognises resolves to empty, which stores nothing and leaves the
// provider's own answer in place.
func (s *RankingSync) saveAppearance(ctx context.Context, teamID common.TeamID, rt enrichment.RankedTeam) {
	country := enrichment.CountryCode(rt.Identity.Country)
	if ctx.Err() != nil || s.TeamLogos == nil || (rt.Identity.LogoURL == "" && country == "") {
		return
	}
	if err := s.TeamLogos.SetRankingAppearance(ctx, teamID, s.Source, rt.Identity.LogoURL, country); err != nil {
		s.Log.Warn("team appearance save failed", "source", s.Source, "reason", common.OperationalFailure(err))
	}
}

// backfillAppearance fills crests and countries from a cached feed without rewriting
// rankings. Appearance can gain new fields even when the ranking snapshot hasn't
// changed.
//
// Run once at startup, bounded by MaxTeams; matching stored values aren't rewritten.
func (s *RankingSync) backfillAppearance(ctx context.Context, ranked []enrichment.RankedTeam) {
	if ctx.Err() != nil || s.TeamLogos == nil {
		return
	}
	candidates, err := s.buildCandidates(ctx)
	if err != nil {
		s.Log.Warn("appearance backfill skipped", "source", s.Source, "reason", common.OperationalFailure(err))
		return
	}
	for _, rt := range ranked {
		if ctx.Err() != nil {
			return
		}
		teamID, ok := s.resolveTeam(ctx, candidates, rt)
		if ctx.Err() != nil {
			return
		}
		if !ok && s.Catalog != nil {
			var err error
			teamID, err = s.Catalog.ImportRankedTeam(ctx, s.Source, rt.Identity)
			if err != nil {
				s.Log.Warn("catalogue backfill failed", "reason", common.OperationalFailure(err))
				continue
			}
			if err := s.Rankings.SaveRanking(ctx, enrichment.NewTeamRanking(teamID, rt)); err != nil {
				s.Log.Warn("ranking backfill failed", "reason", common.OperationalFailure(err))
				continue
			}
			ok = true
		}
		if !ok {
			continue
		}
		if s.Rosters != nil {
			if err := s.Rosters.ImportRankingRoster(ctx, s.Source, enrichment.NewTeamRanking(teamID, rt)); err != nil {
				s.Log.Warn("roster backfill failed", "reason", common.OperationalFailure(err))
			}
		}
		s.saveAppearance(ctx, teamID, rt)
	}
}

// RefreshFromCache adopts a newer result already held by the provider, without starting
// a paid run. Use it at startup to collect work that finished while the bot was down.
//
// Fetch outside the cluster lock so network I/O doesn't pin a pooled connection.
// Lock only for writes. This catch-up never starts remote work or records a failure;
// the scheduled job can try again if the cache is unavailable.
func (s *RankingSync) RefreshFromCache(ctx context.Context) {
	cached, ok := s.Provider.(enrichment.CachedRankingProvider)
	if !ok {
		return
	}
	ranked, err := cached.FetchLatestCached(ctx)
	if err != nil {
		s.Log.Warn("startup ranking refresh failed, leaving the scheduled sync to it", "source", s.Source, "reason", common.OperationalFailure(err))
		return
	}
	if ctx.Err() != nil || len(ranked) == 0 {
		return
	}
	_, err = s.Lock.Execute(ctx, s.lockKey(), func(ctx context.Context) error {
		fresher, err := s.newerThanRecorded(ctx, ranked)
		if err != nil {
			return err
		}
		if fresher {
			s.recordChannel(ctx, s.Channel, ranked, nil)
			if s.apply(ctx, ranked, "rankings refreshed from the provider's last finished run") {
				s.useChannel(ctx, s.Channel, ranked)
			}
			return nil
		}
		// Same snapshot, but not necessarily the same columns filled from
		// it — see backfillAppearance.
		s.backfillAppearance(ctx, ranked)
		return nil
	})
	if err != nil {
		s.Log.Error("startup ranking refresh failed", "source", s.Source, "reason", common.OperationalFailure(err))
	}
}

// newerThanRecorded reports whether the cached feed post-dates this
// source's last successful sync. Compared on the ranking's own published
// date, not on when it was read: re-applying a snapshot we already hold
// would be write traffic for nothing.
func (s *RankingSync) newerThanRecorded(ctx context.Context, ranked []enrichment.RankedTeam) (bool, error) {
	var published time.Time
	for _, rt := range ranked {
		if rt.PublishedAt.After(published) {
			published = rt.PublishedAt
		}
	}
	if published.IsZero() {
		return false, nil
	}
	state, err := s.State.State(ctx, s.Source)
	if err != nil {
		return false, err
	}
	if state == nil {
		return true, nil
	}
	if state.AppliedPublishedAt != nil {
		return published.After(*state.AppliedPublishedAt), nil
	}
	// Reapply the recorded active snapshot once to establish its publication date.
	if s.ChannelState != nil && s.Channel != "" && state.ActiveChannel == s.Channel {
		for _, channel := range state.Channels {
			if channel.Channel == s.Channel && channel.PublishedAt != nil {
				return !published.Before(*channel.PublishedAt), nil
			}
		}
	}
	return state.LastSuccessAt == nil || published.After(*state.LastSuccessAt), nil
}

func (s *RankingSync) recordFailure(ctx context.Context, err error) {
	s.observe("error")
	recordSyncFailure(ctx, s.State, s.Source, s.Log, "ranking", err)
}

// buildCandidates loads game-scoped names, aliases and independent match-provider rosters.
func (s *RankingSync) buildCandidates(ctx context.Context) ([]enrichment.TeamCandidate, error) {
	// Only the games this feed ranks: see enrichment.RanksGame
	// for what goes wrong when a ranking is matched against a team from a
	// game it knows nothing about.
	teams, err := s.Teams.ListTeams(ctx, enrichment.RankedGames(s.Source)...)
	if err != nil {
		return nil, err
	}
	aliases, err := s.Identity.AllAliases(ctx)
	if err != nil {
		return nil, err
	}
	teamIDs := make([]common.TeamID, len(teams))
	for i, t := range teams {
		teamIDs[i] = t.ID
	}
	var rankings map[common.TeamID]enrichment.TeamRanking
	var localRosters map[common.TeamID][]string
	if verifier, ok := s.Identity.(enrichment.RankingIdentityVerifier); ok {
		localRosters, err = verifier.CandidateRosters(ctx, teamIDs)
	} else {
		rankings, err = s.Rankings.FindRankings(ctx, teamIDs, s.Source)
	}
	if err != nil {
		return nil, err
	}
	candidates := make([]enrichment.TeamCandidate, len(teams))
	for i, t := range teams {
		candidates[i] = enrichment.TeamCandidate{TeamID: t.ID, Name: t.Name, Aliases: aliases[t.ID]}
		if localRosters != nil {
			candidates[i].Roster = localRosters[t.ID]
		} else if ranking, ok := rankings[t.ID]; ok {
			candidates[i].Roster = ranking.Roster
		}
	}
	return candidates, nil
}

// resolveTeam tries the cheap, already-confirmed mapping first (this
// Source's provider publishes no stable team IDs of its own, so the
// normalized team name is used as the stable "external ID" for it),
// falling back to MatchTeam's name/alias/roster pipeline and persisting a
// new mapping when that succeeds.
func (s *RankingSync) resolveTeam(ctx context.Context, candidates []enrichment.TeamCandidate, ranked enrichment.RankedTeam) (common.TeamID, bool) {
	identity := ranked.Identity
	externalID := identity.ExternalID
	if externalID == "" {
		externalID = enrichment.NormalizeTeamName(identity.Name)
	}
	var id *common.TeamID
	var err error
	if verifier, ok := s.Identity.(enrichment.RankingIdentityVerifier); ok {
		id, err = verifier.FindVerifiedTeam(ctx, s.Source, externalID, identity, ranked.PublishedAt)
	} else {
		id, err = s.Identity.FindTeamByExternalID(ctx, s.Source, externalID)
	}
	if err != nil {
		if ctx.Err() != nil {
			return common.TeamID{}, false
		}
		s.Log.Warn("ranking identity lookup failed", "source", s.Source, "reason", common.OperationalFailure(err))
	}
	if id != nil {
		return *id, true
	}

	teamID, confidence, ok := enrichment.MatchTeam(candidates, identity)
	if !ok {
		return common.TeamID{}, false
	}
	if err := s.Identity.SaveIdentity(ctx, teamID, s.Source, externalID, identity.Name, confidence); err != nil {
		s.Log.Warn("ranking identity save failed", "source", s.Source, "reason", common.OperationalFailure(err))
	}
	return teamID, true
}

func (s *RankingSync) observe(result string) {
	if s.Metrics != nil {
		s.Metrics.RankingOutcomes.WithLabelValues(string(s.Source), result).Inc()
	}
}

func (s *RankingSync) observeItems(fetched, matched, unmatched, failed int) {
	if s.Metrics != nil {
		for result, count := range map[string]int{"fetched": fetched, "matched": matched, "unmatched": unmatched, "failed_writes": failed} {
			s.Metrics.RankingItems.WithLabelValues(string(s.Source), result).Add(float64(count))
		}
	}
}

func (s *RankingSync) observeSuccessTime() {
	if s.Metrics != nil {
		s.Metrics.RankingLastSuccess.WithLabelValues(string(s.Source)).Set(float64(time.Now().Unix()))
	}
}

func (s *RankingSync) recordChannel(ctx context.Context, channel string, teams []enrichment.RankedTeam, err error) {
	if channel == "" || s.ChannelState == nil || errors.Is(err, enrichment.ErrFetchPending) {
		return
	}
	detail := ""
	if err != nil {
		detail = common.OperationalFailure(err)
	}

	if err := s.ChannelState.RecordRankingChannel(ctx, s.Source, channel, latestRankingPublication(teams), detail); err != nil {
		s.Log.Warn("ranking channel state unavailable", "reason", common.OperationalFailure(err))
	}
}
func latestRankingPublication(teams []enrichment.RankedTeam) *time.Time {
	var published *time.Time
	for _, team := range teams {
		if published == nil || team.PublishedAt.After(*published) {
			at := team.PublishedAt
			published = &at
		}
	}
	if published != nil && published.IsZero() {
		return nil
	}
	return published
}

func (s *RankingSync) useChannel(ctx context.Context, channel string, teams []enrichment.RankedTeam) {
	if channel == "" || s.ChannelState == nil {
		return
	}
	if err := s.ChannelState.UseRankingChannel(ctx, s.Source, channel, latestRankingPublication(teams)); err != nil {
		s.Log.Warn("ranking active channel unavailable", "reason", common.OperationalFailure(err))
	}
}

func (s *RankingSync) writeRankings(ctx context.Context, candidates []enrichment.TeamCandidate, ranked []enrichment.RankedTeam) (matched, unmatched, failed int) {

	for _, rt := range ranked {
		if ctx.Err() != nil {
			return
		}
		teamID, ok := s.resolveTeam(ctx, candidates, rt)
		if ctx.Err() != nil {
			return
		}
		if !ok && s.Catalog != nil {
			var err error
			teamID, err = s.Catalog.ImportRankedTeam(ctx, s.Source, rt.Identity)
			if err != nil {
				s.Log.Error("ranking team import failed", "reason", common.OperationalFailure(err))
				failed++
				continue
			}
			ok = true
		}
		if !ok {
			unmatched++
			continue
		}
		matched++
		if err := s.Rankings.SaveRanking(ctx, enrichment.NewTeamRanking(teamID, rt)); err != nil {
			s.Log.Error("ranking save failed", "source", s.Source, "reason", common.OperationalFailure(err))
			failed++
		}
		if ctx.Err() != nil {
			return
		}
		if s.Rosters != nil {
			if err := s.Rosters.ImportRankingRoster(ctx, s.Source, enrichment.NewTeamRanking(teamID, rt)); err != nil {
				s.Log.Error("ranking roster import failed", "reason", common.OperationalFailure(err))
				failed++
			}
		}
		s.saveAppearance(ctx, teamID, rt)
	}

	return
}
