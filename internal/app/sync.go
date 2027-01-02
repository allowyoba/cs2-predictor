package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// CompetitionSynchronization runs the three scheduled jobs that keep the
// Postgres catalog in sync with the configured competition providers and
// react to state changes. Every run is guarded by ClusterLock so only one
// instance in a multi-instance deployment executes it at a time.
type CompetitionSynchronization struct {
	PollClosures interface {
		QueuePollClosures(context.Context, competition.Match) error
		DeliverPollClosures(context.Context, time.Time, func(context.Context, common.PollID, prediction.PollStatus) error) (int, error)
	}
	DeadlineResponses DeadlineResponses
	DeadlineReady     func(context.Context)
	Snapshots         MatchSnapshots
	Reactions         EventReactions
	Gateway           *CompetitionProviderGateway
	RunTx             TxRunner
	PollSchedules     PollScheduleQueue
	DeadlineChecks    DeadlineCheckStore
	DeadlineProvider  MatchDeadlineProvider
	Catalog           competition.Catalog
	Subscriptions     subscription.Repository
	Chats             chat.Repository
	// ActiveChats is the chat-wide fan-out view (announceBigEvent). Declared
	// as its own narrow dependency rather than type-asserted off Chats at
	// call time, so a wiring mistake is a compile error instead of a feature
	// that silently announces nothing.
	ActiveChats     chat.ActiveChatLister
	Predictions     *prediction.Service
	Settlement      *ResultSettlementService
	EventCompletion *EventCompletionService
	// TeamMatch resolves a team with no cached Valve VRS ranking against
	// Valve's feed (auto-accepting a near-certain name match, or opening a
	// review request) — nil disables the whole pipeline, same as any other
	// optional enrichment dependency here.
	TeamMatch *TeamMatchService
	// TargetCrossSell offers a one-tap tournament subscribe to chats that
	// follow a team newly seen playing in it (requirement (b)) — nil
	// disables the offer entirely, same as every other optional dependency
	// here.
	TargetCrossSell *TargetCrossSellService
	FollowFeed      subscription.FeedRepository
	// EventOffers owns the "tell this chat about this tournament" decision,
	// shared with the scheduled sweep that catches whatever discovery-time
	// announcing misses — nil disables announcing, same as every other
	// optional dependency here.
	EventOffers *EventOfferReconciler
	Outbox      common.Outbox
	// Switches decides which chats asked to hear about new tournaments.
	Switches common.NotifySwitchboard
	Lock     common.ClusterLock
	Clock    common.Clock
	Metrics  *Metrics
	Log      *slog.Logger
	// MatchSyncColdInterval is how often the match sync sweeps every
	// subscribed tournament rather than only the ones with something
	// happening. Zero disables the split and fetches everything on every
	// run. Only ever read and written by the match sync itself, which one
	// cluster lock serializes.
	MatchSyncColdInterval time.Duration
	MatchSyncInterval     time.Duration
	lastRegularMatchSync  time.Time
	lastFullMatchSync     time.Time
	fullMatchSyncTimedOut bool
	matchSyncRetries      map[common.EventID]struct{}
}

func (s *CompetitionSynchronization) guarded(ctx context.Context, name string, action func(ctx context.Context) error) {
	acquired, err := s.Lock.Execute(ctx, "cs2predictor:"+name, action)
	if err != nil {
		s.Metrics.SyncRuns.WithLabelValues(name, "failure").Inc()
		s.Log.Error("scheduled job failed", "job", name, "reason", common.OperationalFailure(err))
		return
	}
	if !acquired {
		s.Log.Debug("scheduled job skipped, idle or already owned", "job", name)
	}
}

func (s *CompetitionSynchronization) DiscoverEvents(ctx context.Context) {
	s.guarded(ctx, "discover-events", func(ctx context.Context) error {
		loaded, fetchErr := s.Gateway.UpcomingEvents(ctx)
		if fetchErr != nil && len(loaded) == 0 {
			return fetchErr
		}
		// One event's processing failing (a transient DB blip, or bad data
		// for that one event) must not stop every event ordered after it in
		// this batch from being discovered — same per-item resilience as
		// announceBigEvent/fanOutNewPolls below. Each event is independent
		// and a retried next run safely reprocesses whatever didn't finish.
		if err := ctx.Err(); err != nil {
			return err
		}
		known := s.discoverySnapshot(ctx, loaded)
		failed := 0
		for _, event := range loaded {
			if err := ctx.Err(); err != nil {
				return err
			}
			previous, exists := known[event.ID]
			// A repeated ID may have changed earlier in this batch.
			delete(known, event.ID)
			if exists && sameDiscoveryEvent(previous, event) {
				continue
			}
			if err := s.discoverOneEvent(ctx, event); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				s.Log.Error("event discovery failed for one event, continuing with the rest", "reason", common.OperationalFailure(err))
				failed++
				continue
			}
		}
		// "partial" (rather than always "success") makes a run that silently
		// dropped some events visible in metrics — without it, a dashboard/
		// alert keyed on the failure label would never fire for this job no
		// matter how many individual events failed, since the run itself
		// always returns nil to guarded().
		result := "success"
		if failed > 0 || fetchErr != nil {
			result = "partial"
		}
		s.Metrics.SyncRuns.WithLabelValues("events", result).Inc()
		s.Metrics.SyncEntities.WithLabelValues("events").Observe(float64(len(loaded)))
		s.Log.Info("event catalog synchronized", "count", len(loaded), "failed", failed, "fetchError", common.OperationalFailure(fetchErr))
		return nil
	})
}

func (s *CompetitionSynchronization) discoverySnapshot(ctx context.Context, events []competition.Event) map[common.EventID]competition.Event {
	ids := make([]common.EventID, len(events))
	for i, event := range events {
		ids[i] = event.ID
	}
	stored, err := s.Catalog.FindEvents(ctx, ids)
	if err != nil {
		return nil
	}
	known := make(map[common.EventID]competition.Event, len(stored))
	for _, event := range stored {
		known[event.ID] = event
	}
	return known
}

func sameDiscoveryEvent(a, b competition.Event) bool {
	if !sameOptionalTime(a.StartsAt, b.StartsAt) || !sameOptionalTime(a.EndsAt, b.EndsAt) {
		return false
	}
	a.StartsAt, a.EndsAt = b.StartsAt, b.EndsAt
	return a == b
}

func (s *CompetitionSynchronization) discoverOneEvent(ctx context.Context, event competition.Event) error {
	return inTransaction(ctx, s.RunTx, func(ctx context.Context) error {
		previous, err := s.Catalog.FindEvent(ctx, event.ID)
		if err != nil {
			return err
		}
		if _, err = s.Catalog.SaveEvent(ctx, event); err != nil {
			return err
		}
		// Historical events first seen after completion have no participants.
		closing := event.Status == competition.EventFinished && previous != nil && previous.Status != competition.EventFinished
		opening := previous == nil && event.Tier.IsTopTier() && event.IsSubscribable(s.Clock.Now())
		if !closing && !opening {
			return nil
		}
		if s.Reactions != nil {
			return s.Reactions.QueueEventReaction(ctx, event.ID, closing)
		}
		return s.reactToEvent(ctx, event.ID, closing)
	})
}

const matchSyncLock = "synchronize-matches"

func (s *CompetitionSynchronization) matchSyncEventIDs(ctx context.Context) ([]common.EventID, error) {
	if source, ok := s.Subscriptions.(interface {
		MatchSyncEventIDs(context.Context) ([]common.EventID, error)
	}); ok {
		return source.MatchSyncEventIDs(ctx)
	}
	return s.Subscriptions.ActiveEventIDs(ctx)
}

func (s *CompetitionSynchronization) subscribedEvents(ctx context.Context) ([]competition.Event, error) {
	eventIDs, err := s.matchSyncEventIDs(ctx)
	if err != nil {
		return nil, err
	}
	if s.FollowFeed != nil {
		following, err := s.FollowFeed.CandidateEventIDs(ctx)
		if err != nil {
			return nil, err
		}
		eventIDs = append(eventIDs, following...)
	}
	return s.loadSyncEvents(ctx, eventIDs)
}

// SynchronizeMatches fetches a single global, distinct match snapshot for
// subscriptions and outstanding poll results — fan-out to chats happens
// only after persistence, never a second external call per chat.
func (s *CompetitionSynchronization) SynchronizeMatches(ctx context.Context) {
	s.Gateway.retryFreshness(ctx)
	ctx = withPublicationReads(ctx)
	s.guarded(ctx, "fetch-match-snapshots", func(ctx context.Context) error {
		rev, err := s.beginScheduledSnapshot(ctx)
		if err != nil || (s.Snapshots != nil && rev == 0) {
			return err
		}
		activeEvents, err := s.subscribedEvents(ctx)
		if err != nil {
			return err
		}
		if len(activeEvents) == 0 {
			return nil
		}
		// Not every subscribed tournament needs asking about every few
		// minutes. A match that starts on Saturday can't change in a way
		// anybody notices on Wednesday, while a match being played right
		// now changes every round. Splitting the two is what keeps the
		// provider's request budget spent on the matches people are
		// watching — see selectEventsToSync.
		previousRegular := s.lastRegularMatchSync
		activeEvents, fullSweep := s.matchSyncBatch(ctx, activeEvents)
		if rev != 0 && (fullSweep || !previousRegular.Equal(s.lastRegularMatchSync)) {
			if err := s.saveSchedule(ctx, rev, fullSweep); err != nil {
				return err
			}
		}
		if len(activeEvents) == 0 {
			return nil
		}
		defer s.recordFullMatchSyncTimeout(ctx, fullSweep)

		// Matches can return both a non-empty slice AND an error: one
		// provider group failing (e.g. an open circuit breaker) must not
		// discard matches successfully fetched for a different, healthy
		// provider's events — so whatever did come back is processed
		// (and persisted) regardless, before the error is surfaced. Each
		// match is independent of the others, so — same per-item
		// resilience as announceBigEvent/fanOutNewPolls below — one match's
		// processing failure must not stop every match ordered after it in
		// this batch from being processed too.
		observedAfter := s.Clock.Now()
		fetchStarted := time.Now()
		loaded, err := s.fetchMatchSnapshot(ctx, activeEvents, fullSweep)
		fetchDuration := time.Since(fetchStarted)
		s.Metrics.RecordBusiness("match_snapshot_fetch", matchSyncStageResult(err, err != nil && len(loaded) > 0), fetchDuration, len(loaded))
		incomplete := incompleteMatchSnapshots(activeEvents, err)
		if s.Snapshots != nil {
			s.recordMatchSyncProgress(observedAfter, fullSweep, &matchSyncReport{}, err)
			if pubErr := s.publishMatches(ctx, rev, observedAfter, activeEvents, incomplete, loaded); pubErr != nil {
				return errors.Join(err, pubErr)
			}
			return err
		}
		if markErr := s.setMatchSnapshotsIncomplete(ctx, incomplete, true); markErr != nil {
			return errors.Join(err, markErr)
		}
		return s.applyFetched(ctx, fetchedMatches{started: observedAfter, events: activeEvents, matches: loaded, incomplete: incomplete, fetchErr: err, full: fullSweep, fetchDuration: fetchDuration})
	})
}

func (s *CompetitionSynchronization) fetchMatchSnapshot(ctx context.Context, events []competition.Event, full bool) ([]competition.Match, error) {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return s.Gateway.matches(ctx, events, full)
	}
	// Reserve part of the remaining budget to save results from completed batches.
	remaining := time.Until(deadline)
	fetchCtx, cancel := context.WithTimeout(ctx, remaining-remaining/3)
	defer cancel()
	return s.Gateway.matches(fetchCtx, events, full)
}

func (s *CompetitionSynchronization) recordFullMatchSyncTimeout(ctx context.Context, fullSweep bool) {
	s.fullMatchSyncTimedOut = fullSweep && errors.Is(ctx.Err(), context.DeadlineExceeded)
}

func matchSyncStageResult(err error, partial bool) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case partial:
		return "partial"
	case err != nil:
		return "error"
	default:
		return "success"
	}
}

func incompleteMatchSnapshots(events []competition.Event, fetchErr error) []common.EventID {
	if fetchErr == nil {
		return nil
	}
	if partial, ok := errors.AsType[*competition.PartialMatchFetchError](fetchErr); ok {
		return partial.FailedEventIDs
	}
	ids := make([]common.EventID, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	return ids
}

func (s *CompetitionSynchronization) setMatchSnapshotsIncomplete(ctx context.Context, ids []common.EventID, incomplete bool) error {
	if store, ok := s.Catalog.(interface {
		SetMatchSnapshotIncomplete(context.Context, []common.EventID, bool) error
	}); ok && len(ids) > 0 {
		return store.SetMatchSnapshotIncomplete(ctx, ids, incomplete)
	}
	return nil
}

func (s *CompetitionSynchronization) clearCompleteMatchSnapshots(ctx context.Context, events []competition.Event, incomplete []common.EventID, report matchSyncReport) error {
	blocked := make(map[common.EventID]bool, len(incomplete))
	for _, id := range incomplete {
		blocked[id] = true
	}
	var complete []common.EventID
	for _, event := range events {
		if _, failed := report.retries[event.ID]; !failed && !blocked[event.ID] {
			complete = append(complete, event.ID)
		}
	}
	return s.setMatchSnapshotsIncomplete(ctx, complete, false)
}

func (s *CompetitionSynchronization) applyMatchSnapshot(ctx context.Context, b fetchedMatches) (matchSyncReport, error) {
	matches, fetchErr := b.matches, b.fetchErr
	var report matchSyncReport
	if len(matches) == 0 {
		return report, ctx.Err()
	}
	incomplete := make(map[common.EventID]bool)
	if partial, ok := errors.AsType[*competition.PartialMatchFetchError](fetchErr); ok {
		for _, id := range partial.FailedEventIDs {
			incomplete[id] = true
		}
	}
	// Queued snapshots already own the writer lock from before ReadSnapshot.
	if b.revision != 0 {
		return s.processMatchBatch(ctx, b, incomplete)
	}
	_, err := s.withMatchLock(ctx, "match_snapshot_lock", -1, 250*time.Millisecond, func(ctx context.Context) error {
		var processErr error
		report, processErr = s.processMatches(ctx, matches, incomplete)
		return processErr
	})
	return report, err
}

// A negative wait uses the job deadline. The acquisition budget never cancels an active write.
func (s *CompetitionSynchronization) withMatchLock(ctx context.Context, metric string, wait, interval time.Duration, run func(context.Context) error) (bool, error) {
	start := time.Now()
	waiting := ctx
	var timer *time.Timer
	if wait > 0 {
		var cancel context.CancelFunc
		waiting, cancel = context.WithCancel(ctx)
		timer = time.AfterFunc(wait, cancel)
		defer timer.Stop()
		defer cancel()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		acquired, err := s.Lock.Execute(waiting, "cs2predictor:"+matchSyncLock, func(owner context.Context) error {
			if timer != nil && !timer.Stop() {
				return ctx.Err()
			}
			if err := owner.Err(); err != nil {
				return err
			}
			s.observeSettlementWork(metric, "success", start, 0)
			return run(owner)
		})
		if acquired {
			return true, err
		}
		if err != nil && waiting.Err() == nil {
			s.observeSettlementWork(metric, "error", start, 0)
			return false, err
		}
		if wait == 0 {
			s.observeSettlementWork(metric, "lock_busy", start, 0)
			return false, ctx.Err()
		}
		select {
		case <-waiting.Done():
			s.observeSettlementWork(metric, "timeout", start, 0)
			return false, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *CompetitionSynchronization) recordMatchApplyFailure(report matchSyncReport, incomplete []common.EventID, loaded int, fetchDuration, applyDuration time.Duration, err error) error {
	// A sweep with no fetched matches still yields to the hot pass.
	if loaded > 0 {
		s.keepMatchSyncRetries(report.retries, incomplete)
	}
	return fmt.Errorf("apply match snapshot: %d of %d matches processed (fetch %s, apply %s): %w",
		report.processed, loaded, fetchDuration.Round(time.Millisecond), applyDuration.Round(time.Millisecond), err)
}

func (s *CompetitionSynchronization) recordMatchSyncProgress(observedAt time.Time, fullSweep bool, report *matchSyncReport, err error) bool {
	partial, canRetryEvents := errors.AsType[*competition.PartialMatchFetchError](err)
	if err != nil && !canRetryEvents {
		s.keepMatchSyncRetries(report.retries, nil)
		return false
	}
	if canRetryEvents {
		for _, id := range partial.FailedEventIDs {
			report.addFailure(id)
		}
	}
	s.matchSyncRetries = report.retries
	if fullSweep {
		s.lastFullMatchSync = observedAt
	}
	return true
}

func (s *CompetitionSynchronization) keepMatchSyncRetries(retries map[common.EventID]struct{}, incomplete []common.EventID) {
	if s.matchSyncRetries == nil && (len(retries) > 0 || len(incomplete) > 0) {
		s.matchSyncRetries = make(map[common.EventID]struct{}, len(retries)+len(incomplete))
	}
	maps.Copy(s.matchSyncRetries, retries)
	for _, id := range incomplete {
		s.matchSyncRetries[id] = struct{}{}
	}
}

func (s *CompetitionSynchronization) loadSyncEvents(ctx context.Context, ids []common.EventID) ([]competition.Event, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ordered := make([]common.EventID, 0, len(ids))
	seen := make(map[common.EventID]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			ordered = append(ordered, id)
		}
	}
	events, err := s.Catalog.FindEvents(ctx, ordered)
	if err != nil {
		return nil, err
	}
	byID := make(map[common.EventID]competition.Event, len(events))
	for _, event := range events {
		byID[event.ID] = event
	}
	active := make([]competition.Event, 0, len(events))
	for _, id := range ordered {
		if event, ok := byID[id]; ok {
			active = append(active, event)
		}
	}
	return active, nil
}

type matchSnapshotStartKey struct{}
type completionBatchKey struct{}
type crossSellBatchKey struct{}

type matchSyncReport struct {
	processed int
	failed    int
	retries   map[common.EventID]struct{}
}

func (r *matchSyncReport) addFailure(id common.EventID) {
	r.failed++
	if r.retries == nil {
		r.retries = make(map[common.EventID]struct{})
	}
	r.retries[id] = struct{}{}
}

func (s *CompetitionSynchronization) processMatches(ctx context.Context, matches []competition.Match, incomplete map[common.EventID]bool) (matchSyncReport, error) {
	return s.processMatchBatch(ctx, fetchedMatches{matches: matches}, incomplete)
}

func (s *CompetitionSynchronization) processMatchBatch(ctx context.Context, b fetchedMatches, incomplete map[common.EventID]bool) (matchSyncReport, error) {
	completions := map[common.EventID]competition.Event{}
	offers := map[common.EventID]struct{}{}
	ctx = context.WithValue(ctx, completionBatchKey{}, completions)
	ctx = context.WithValue(ctx, crossSellBatchKey{}, offers)
	report := matchSyncReport{}
	// Let completed matches reach settlement before a large snapshot exhausts the job deadline.
	ordered := slices.Clone(b.matches)
	slices.SortStableFunc(ordered, compareMatchResultPriority)
	offset, err := s.resumeSnapshot(ctx, b, ordered, offers, completions)
	if err != nil {
		return report, err
	}
	var nextCheckpoint time.Time
	if b.snapshot != nil && s.Clock != nil {
		nextCheckpoint = s.Clock.Now().Add(snapshotCheckpointInterval)
	}
	for batch := range slices.Chunk(ordered[offset:], 32) {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		previous := s.loadPreviousMatches(ctx, batch)
		for _, m := range batch {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			old, loaded := previous[m.ID]
			var err error
			if loaded {
				delete(previous, m.ID) // A duplicate must read the state after the first write.
				err = s.processMatchWithPrevious(ctx, m, old)
			} else {
				err = s.processMatch(ctx, m)
			}
			if err != nil {
				s.Log.Error("match processing failed for one match, continuing with the rest", "reason", common.OperationalFailure(err))
				report.addFailure(m.EventID)
				continue
			}
			report.processed++
			done := offset + report.processed
			if !nextCheckpoint.IsZero() && report.failed == 0 && done < len(ordered) && !s.Clock.Now().Before(nextCheckpoint) {
				if err := s.checkpointMatches(ctx, b, done, m.ID, offers, completions); err != nil {
					return report, err
				}
				nextCheckpoint = s.Clock.Now().Add(snapshotCheckpointInterval)
			}
		}
	}
	return s.finishMatchBatch(ctx, report, incomplete, offers, completions)
}

func (s *CompetitionSynchronization) finishMatchBatch(ctx context.Context, report matchSyncReport, incomplete map[common.EventID]bool, offers map[common.EventID]struct{}, completions map[common.EventID]competition.Event) (matchSyncReport, error) {
	for eventID := range offers {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if s.TargetCrossSell != nil {
			s.offerTargetCrossSellForEvent(ctx, eventID)
		}
	}
	for _, event := range completions {
		_, failed := report.retries[event.ID]
		if incomplete[event.ID] || failed {
			continue
		}
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if err := s.EventCompletion.Complete(ctx, event); err != nil {
			s.Log.Error("event completion failed after match synchronization", "reason", common.OperationalFailure(err))
			report.addFailure(event.ID)
		}
	}
	return report, nil
}

func (s *CompetitionSynchronization) loadPreviousMatches(ctx context.Context, batch []competition.Match) map[common.MatchID]*competition.Match {
	ids := make([]common.MatchID, 0, len(batch))
	for _, match := range batch {
		ids = append(ids, match.ID)
	}
	previous, err := loadMatchBatch(ctx, s.Catalog, ids)
	if err != nil {
		s.Log.Warn("batch match lookup failed, falling back to individual lookups", "error", err)
	}
	return previous
}

// A nil map requests individual lookups. A nil entry means the match was absent.
func loadMatchBatch(ctx context.Context, source competition.Catalog, ids []common.MatchID) (map[common.MatchID]*competition.Match, error) {
	catalog, ok := source.(interface {
		FindMatchesByIDs(context.Context, []common.MatchID) ([]competition.Match, error)
	})
	if !ok || len(ids) < 2 {
		return nil, nil
	}
	matches, err := catalog.FindMatchesByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	previous := make(map[common.MatchID]*competition.Match, len(ids))
	for _, id := range ids {
		previous[id] = nil
	}
	for i := range matches {
		previous[matches[i].ID] = &matches[i]
	}
	return previous, nil
}

func compareMatchResultPriority(a, b competition.Match) int {
	aFinished := a.Status == competition.MatchFinished && a.Score != nil
	bFinished := b.Status == competition.MatchFinished && b.Score != nil
	if aFinished != bFinished {
		if aFinished {
			return -1
		}
		return 1
	}
	if !aFinished {
		return 0
	}
	return matchResultTimestamp(b).Compare(matchResultTimestamp(a))
}

func matchResultTimestamp(m competition.Match) time.Time {
	for _, timestamp := range []*time.Time{m.FinishedAt, m.ActualStartedAt, m.ScheduledAt} {
		if timestamp != nil {
			return *timestamp
		}
	}
	return time.Time{}
}

// ReconcileEventCompletions is the self-healing sweep for the "the
// tournament's matches all finished but its recap never went out" case —
// e.g. a provider that stops updating an event's own status field even
// though every match under it reached a terminal state, so the
// status-transition checks in discoverOneEvent/processMatch never fire.
//
// It costs nothing to run this on every subscribed event, every time:
// EventCompletionService.Complete already re-derives "is this event
// over" from the matches themselves rather than trusting
// event.Status, and completeForChat is hash-guarded per chat, so calling
// it again for an event that already got its recap is a no-op read.
func (s *CompetitionSynchronization) ReconcileEventCompletions(ctx context.Context) {
	s.guarded(ctx, "reconcile-event-completions", func(ctx context.Context) error {
		eventIDs, err := s.Subscriptions.ActiveEventIDs(ctx)
		if err != nil {
			return err
		}
		if s.FollowFeed != nil {
			ids, err := s.FollowFeed.CandidateEventIDs(ctx)
			if err != nil {
				return err
			}
			eventIDs = append(eventIDs, ids...)
		}
		checked, failed := 0, 0
		seen := make(map[common.EventID]bool, len(eventIDs))
		for _, id := range eventIDs {
			if err := ctx.Err(); err != nil {
				return err
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			event, err := s.Catalog.FindEvent(ctx, id)
			if err != nil {
				s.Log.Error("event completion reconciliation could not load event", "eventId", id.Value, "error", err)
				failed++
				continue
			}
			if event == nil {
				continue
			}
			checked++
			if err := s.EventCompletion.Complete(ctx, *event); err != nil {
				s.Log.Error("event completion reconciliation failed for one event, continuing with the rest",
					"eventId", event.ID.Value, "error", err)
				failed++
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		result := "success"
		if failed > 0 {
			result = "partial"
		}
		s.Metrics.SyncRuns.WithLabelValues("event-completions", result).Inc()
		s.Log.Info("event completion reconciliation swept", "checked", checked, "failed", failed)
		return nil
	})
}

func (s *CompetitionSynchronization) RecoverPollVotes(ctx context.Context) {
	s.guarded(ctx, "recover-poll-votes", s.Predictions.RecoverEarlyVotes)
}

func (s *CompetitionSynchronization) CloseDuePolls(ctx context.Context) {
	s.guarded(ctx, "close-due-polls", func(ctx context.Context) error {
		var count int
		var err error
		if s.PollClosures != nil {
			count, err = s.PollClosures.DeliverPollClosures(ctx, s.Clock.Now(), s.Predictions.DeliverClosure)
			if err != nil {
				err = errors.New("poll closure pending retry")
			}
		} else {
			count, err = s.Predictions.CloseDue(ctx, s.Clock.Now())
		}
		if err != nil {
			if count == 0 {
				return err
			}
			// Some polls closed even though others in this batch failed —
			// same per-item resilience as DiscoverEvents/SynchronizeMatches
			// above: a partial batch must not be reported as a failed run
			// (guarded() would log/count it as a total failure), but the
			// failures themselves must still be visible rather than
			// silently swallowed.
			s.Log.Error("closing due polls: some polls failed to close, continuing with the rest", "closed", count, "error", err)
		}
		if count > 0 {
			s.Log.Info("closed due prediction polls", "count", count)
		}
		return nil
	})
}

// MatchSyncHotLead is how close a match has to be before its tournament is
// polled at the full rate. Poll creation happens hours ahead and every
// downstream reaction (closing, settling) keys off a status change, so an
// hour and a half is comfortably more than the freshness anybody can
// perceive — while still covering a schedule that moved.
const MatchSyncHotLead = 90 * time.Minute

// selectEventsToSync checks hot tournaments every run: matches starting soon, in play
// or overdue for a result. Sweep cold tournaments less often to pick up future schedule
// changes without rereading them constantly.
//
// An event with no local matches is always hot, since its first fetch creates the
// polls.
func (s *CompetitionSynchronization) selectEventsToSync(ctx context.Context, events []competition.Event) ([]competition.Event, bool) {
	now := s.Clock.Now()
	fullDue := now.Sub(s.lastFullMatchSync) >= s.MatchSyncColdInterval
	// Give hot tournaments one turn before retrying an overdue full sweep.
	afterTimeout := s.fullMatchSyncTimedOut
	s.fullMatchSyncTimedOut = false
	if s.MatchSyncColdInterval <= 0 || (fullDue && !afterTimeout) {
		return events, true
	}

	activity, err := s.classifyEvents(ctx, events, now.Add(MatchSyncHotLead))
	if err != nil {
		s.Log.Error("could not classify events for the match sync, fetching all of them", "error", err)
		return events, true
	}
	selected := make([]competition.Event, 0, len(events))
	for _, e := range events {
		// An event nothing is known about yet is always fetched: with no
		// local matches there is nothing to decide from, and that first
		// fetch is what creates its polls. A finished one is exempt —
		// there is nothing left to learn about it between sweeps.
		hot, known := activity[e.ID]
		_, retry := s.matchSyncRetries[e.ID]
		if retry || hot || (!known && e.Status != competition.EventFinished) {
			selected = append(selected, e)
		}
	}
	if len(selected) == 0 && fullDue {
		return events, true
	}
	return selected, false
}

type matchSyncCatalog interface {
	MatchSyncActivity(context.Context, []common.EventID, time.Time) (map[common.EventID]bool, error)
}

// classifyEvents maps known events to whether they need frequent synchronization.
func (s *CompetitionSynchronization) classifyEvents(ctx context.Context, events []competition.Event,
	hotBefore time.Time) (map[common.EventID]bool, error) {
	ids := make([]common.EventID, 0, len(events))
	for _, e := range events {
		ids = append(ids, e.ID)
	}
	if catalog, supported := s.Catalog.(matchSyncCatalog); supported {
		return catalog.MatchSyncActivity(ctx, ids, hotBefore)
	}
	unstarted, err := s.Catalog.FindUnstartedMatchesForEvents(ctx, ids)
	if err != nil {
		return nil, err
	}
	activity := make(map[common.EventID]bool, len(events))
	for _, m := range unstarted {
		activity[m.EventID] = activity[m.EventID] || m.ScheduledAt == nil || !m.ScheduledAt.After(hotBefore)
	}

	live, isLiveCatalog := s.Catalog.(competition.LiveMatchCatalog)
	if !isLiveCatalog {
		for _, e := range events {
			if e.Status == competition.EventRunning {
				activity[e.ID] = true
			}
		}
		return activity, nil
	}
	running, err := live.EventsWithLiveMatches(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range running {
		activity[id] = true
	}
	return activity, nil
}

// reconcileTeamOrder keeps participants and score aligned with the first persisted team
// order. The provider can swap opponents between fetches.
//
// When both incoming teams match the stored pair in reverse, swap them and the score
// together. Unresolved or different participants need no correction.
func reconcileTeamOrder(previous *competition.Match, incoming competition.Match) competition.Match {
	if previous == nil || previous.FirstTeam == nil || previous.SecondTeam == nil ||
		incoming.FirstTeam == nil || incoming.SecondTeam == nil {
		return incoming
	}
	if !sameProviderTeam(previous.FirstTeam, incoming.SecondTeam) || !sameProviderTeam(previous.SecondTeam, incoming.FirstTeam) {
		return incoming
	}
	incoming.FirstTeam, incoming.SecondTeam = incoming.SecondTeam, incoming.FirstTeam
	incoming.Maps = append([]competition.MapScore(nil), incoming.Maps...)
	for i := range incoming.Maps {
		incoming.Maps[i].First, incoming.Maps[i].Second = incoming.Maps[i].Second, incoming.Maps[i].First
	}
	if incoming.Score != nil {
		score := *incoming.Score
		score.First, score.Second = score.Second, score.First
		incoming.Score = &score
	}
	return incoming
}

// Provider IDs survive adoption of a ranking-only team's canonical UUID.
func sameProviderTeam(a, b *competition.Team) bool {
	return a != nil && b != nil && (a.ID == b.ID || (a.ExternalID != "" && a.ExternalID == b.ExternalID))
}

func reconcileMapScores(previous *competition.Match, incoming competition.Match) competition.Match {
	if previous == nil || incoming.Maps != nil {
		return incoming
	}
	sameScore := previous.Score == nil && incoming.Score == nil
	if previous.Score != nil && incoming.Score != nil {
		sameScore = *previous.Score == *incoming.Score
	}
	if sameScore && previous.Format == incoming.Format && sameProviderTeam(previous.FirstTeam, incoming.FirstTeam) && sameProviderTeam(previous.SecondTeam, incoming.SecondTeam) {
		incoming.Maps = previous.Maps
	} else {
		// An unavailable feed cannot validate map scores after a result or opponent correction.
		incoming.Maps = []competition.MapScore{}
	}
	return incoming
}

func (s *CompetitionSynchronization) processMatch(ctx context.Context, incoming competition.Match) error {
	previous, err := s.Catalog.FindMatch(ctx, incoming.ID)
	if err != nil {
		return err
	}
	return s.processMatchWithPrevious(ctx, incoming, previous)
}

func (s *CompetitionSynchronization) processMatchWithPrevious(ctx context.Context, incoming competition.Match, previous *competition.Match) error {
	if observedAt, ok := ctx.Value(matchSnapshotStartKey{}).(time.Time); ok &&
		previous != nil && previous.PollScheduleObservedAt != nil && previous.PollScheduleObservedAt.After(observedAt) {
		return nil
	}
	saved, games, err := s.saveReconciledMatch(ctx, previous, incoming)
	if err != nil {
		return err
	}
	return s.reactToSavedMatch(ctx, saved, previous, games)
}

func (s *CompetitionSynchronization) saveReconciledMatch(ctx context.Context, previous *competition.Match, incoming competition.Match) (competition.Match, []competition.GameResult, error) {
	incoming = reconcileTeamOrder(previous, incoming)
	incoming = reconcileMapScores(previous, incoming)
	games := incoming.GameResults
	incoming.GameResults = nil
	saved, err := s.saveMatchSnapshot(ctx, previous, incoming)
	return saved, games, err
}

func (s *CompetitionSynchronization) reactToSavedMatch(ctx context.Context, incoming competition.Match, previous *competition.Match, games []competition.GameResult) error {
	var err error
	if incoming.Status == competition.MatchFinished {
		if s.PollClosures == nil {
			err = s.closeAndSettleMatch(ctx, incoming)
		}
		s.observeGames(ctx, incoming, games)
		return err
	}
	if s.PollClosures == nil {
		if incoming.ShouldCancelPrediction() {
			_, err = s.Predictions.CancelForMatch(ctx, incoming.ID)
			return err
		}
		if incoming.Status == competition.MatchRunning {
			_, err = s.Predictions.CloseForRunningMatch(ctx, incoming.ID)
			return err
		}
	}

	if incoming.Status == competition.MatchNotStarted && incoming.ParticipantsKnown() &&
		incoming.ScheduledAt != nil && incoming.ScheduledAt.After(s.Clock.Now()) {
		return s.processUpcomingMatch(ctx, incoming, previous)
	}
	return nil
}

func (s *CompetitionSynchronization) processUpcomingMatch(ctx context.Context, incoming competition.Match, previous *competition.Match) error {
	// New followers also need the offer when the participants were already known.
	s.offerTargetCrossSell(ctx, incoming)
	followErr := s.deliverFollowMatches(ctx, incoming)
	var pending []common.RequestID
	if previous == nil || !previous.ParticipantsKnown() {
		pending = s.ensureTeamsMatched(ctx, incoming)
	}
	if s.Subscriptions != nil {
		return errors.Join(followErr, s.fanOutNewPolls(ctx, incoming, pending))
	}
	return followErr
}

func (s *CompetitionSynchronization) settleFinishedMatch(ctx context.Context, match competition.Match) error {
	event, err := s.Catalog.FindEvent(ctx, match.EventID)
	if err != nil || event == nil {
		return err
	}
	if _, err := s.Settlement.Settle(ctx, *event, match); err != nil {
		return err
	}
	if batch, ok := ctx.Value(completionBatchKey{}).(map[common.EventID]competition.Event); ok {
		batch[event.ID] = *event
		return nil
	}
	return s.EventCompletion.Complete(ctx, *event)
}

func (s *CompetitionSynchronization) saveMatchSnapshot(ctx context.Context, previous *competition.Match, incoming competition.Match) (competition.Match, error) {
	err := inTransaction(ctx, s.RunTx, func(ctx context.Context) error {
		if incompleteFinalRepeat(previous, incoming) || unchangedFinalSnapshot(previous, incoming) {
			incoming = *previous
		} else {
			saved, err := s.Catalog.SaveMatch(ctx, incoming)
			if err != nil {
				return err
			}
			incoming = saved
		}
		if s.PollClosures != nil {
			if err := s.PollClosures.QueuePollClosures(ctx, incoming); err != nil {
				return err
			}
		}
		if store, ok := s.Catalog.(pendingSettlementStore); ok && incoming.Status == competition.MatchFinished && incoming.Score != nil {
			return store.QueueMatchSettlement(ctx, incoming.ID, settlementChanged(previous, incoming))
		}
		if s.hasPollSchedule(incoming) {
			if _, err := s.Predictions.Reschedule(ctx, incoming.ID, *incoming.ScheduledAt); err != nil {
				return err
			}
			if err := s.notePollSchedule(ctx, incoming); err != nil {
				return err
			}
		}
		if s.PollSchedules != nil && pollScheduleChanged(previous, incoming) {
			return s.PollSchedules.QueuePollSchedules(ctx, incoming.ID, s.Clock.Now())
		}
		return nil
	})
	return incoming, err
}

func (s *CompetitionSynchronization) hasPollSchedule(match competition.Match) bool {
	if match.ScheduledAt == nil || match.ActualStartedAt != nil {
		return false
	}
	return match.Status == competition.MatchNotStarted ||
		(match.Status == competition.MatchPostponed && match.ScheduledAt.After(s.Clock.Now()))
}

// Queue each tournament once, after all matches in the batch are saved.
// Repeating on the next pass also covers newly subscribed followers.
func (s *CompetitionSynchronization) offerTargetCrossSell(ctx context.Context, incoming competition.Match) {
	if s.TargetCrossSell == nil {
		return
	}
	if offers, _ := ctx.Value(crossSellBatchKey{}).(map[common.EventID]struct{}); offers != nil {
		offers[incoming.EventID] = struct{}{}
		return
	}
	s.offerTargetCrossSellForEvent(ctx, incoming.EventID)
}

func (s *CompetitionSynchronization) offerTargetCrossSellForEvent(ctx context.Context, eventID common.EventID) {
	event, err := s.Catalog.FindEvent(ctx, eventID)
	if err != nil || event == nil {
		if err != nil && s.Log != nil {
			s.Log.Error("target cross-sell lookup failed", "eventId", eventID.Value, "error", err)
		}
		return
	}
	if err := s.TargetCrossSell.DiscoverAndOffer(ctx, *event); err != nil && s.Log != nil {
		s.Log.Error("target cross-sell offer failed", "eventId", event.ID.Value, "error", err)
	}
}

// ensureTeamsMatched is the identity-resolution trigger point: a team only
// ever gets checked against a ranking feed once it shows up in a
// match about to be predicted, not for every team that feed ranks (most of
// which no subscribed chat will ever see) — see
// TeamMatchService.EnsureRequests. Called once per match, not once per
// chat, since the check is identical regardless of which chats end up
// seeing the resulting poll.
func (s *CompetitionSynchronization) ensureTeamsMatched(ctx context.Context, m competition.Match) []common.RequestID {
	if s.TeamMatch == nil {
		return nil
	}
	// The game decides whether there is anything to resolve at all, and it
	// lives on the event rather than the match — see
	// TeamMatchService.EnsureRequests for why a non-CS2 team isn't worth
	// asking a ranking feed about.
	event, err := s.Catalog.FindEvent(ctx, m.EventID)
	if err != nil || event == nil {
		if err != nil {
			s.Log.Error("event lookup failed, skipping team identity resolution", "reason", common.OperationalFailure(err))
		}
		return nil
	}
	var pending []common.RequestID
	for _, team := range [2]*competition.Team{m.FirstTeam, m.SecondTeam} {
		if team == nil {
			continue
		}
		pending = append(pending, s.TeamMatch.EnsureRequests(ctx, event.Game, *team)...)
	}
	return pending
}

// announceBigEvent offers a newly discovered S/A tier tournament to every
// active chat that could still join it, so it surfaces immediately rather
// than only through an explicit /events search.
//
// The decision itself lives in EventOfferReconciler.Decide, which is also
// what the scheduled sweep calls. Discovery-time announcing is an
// optimisation for the common case (the tier was already known the first
// time the event was seen) on top of a path that converges on its own —
// before, it was the only path there was, which is how a tournament whose
// tier resolved a sync later was never announced at all. Both go through
// the same per-(chat, tournament) claim, so neither can repeat the other.
func (s *CompetitionSynchronization) announceBigEvent(ctx context.Context, event competition.Event) error {
	if s.ActiveChats == nil || s.EventOffers == nil {
		return nil
	}
	chats, err := s.ActiveChats.ListActive(ctx)
	if err != nil {
		return err
	}
	// Asked once for the whole fan-out rather than once per chat, the same
	// way this has always read it. Decide leaves the "is this chat already
	// in it?" question to its caller precisely so this stays one query.
	subscribed, err := s.Subscriptions.SubscribedChats(ctx, event.ID)
	if err != nil {
		return err
	}
	following := make(map[common.ChatID]bool, len(subscribed))
	for _, chatID := range subscribed {
		following[chatID] = true
	}
	var failed error
	for _, settings := range chats {
		if following[settings.ChatID] || !settings.GameEnabled(event.Game) {
			continue
		}
		if _, err := s.EventOffers.Decide(ctx, settings, event); err != nil {
			// One chat's failure shouldn't stop the rest of the batch —
			// same per-item resilience as fanOutNewPolls below. The
			// scheduled sweep retries whatever was missed here.
			failed = errors.New("event offer failed")
			continue
		}
	}
	return failed
}

func (s *CompetitionSynchronization) fanOutNewPolls(ctx context.Context, incoming competition.Match, pendingTeamMatches []common.RequestID) error {
	chatIDs, err := publicationSubscribers(ctx, s.Subscriptions, incoming.EventID)
	if err != nil {
		return err
	}
	for _, chatID := range chatIDs {
		// Retry every future match so one failed chat doesn't lose its poll.
		settings, err := publicationChat(ctx, s.Chats, chatID)
		if err != nil {
			s.Log.Error("chat lookup failed, skipping this chat's poll", "chatId", chatID.Value, "matchId", incoming.ID.Value, "error", err)
			continue
		}
		if settings == nil || !settings.Active {
			continue
		}
		topic, err := publicationTopic(ctx, s.Chats, *settings, incoming.EventID)
		if err != nil {
			s.Log.Error("event topic lookup failed, skipping this chat's poll", "chatId", chatID.Value, "matchId", incoming.ID.Value, "error", err)
			continue
		}
		_, created, err := s.Predictions.Ensure(ctx, incoming, chatID, topic)
		if err != nil {
			s.Log.Error("poll creation failed", "chatId", chatID.Value, "matchId", incoming.ID.Value, "error", err)
			continue
		}
		if created && s.Metrics != nil {
			s.Metrics.PredictionPolls.WithLabelValues("created").Inc()
		}

		// This chat's own voters are a natural, contextual crowd to ask
		// about a team whose Valve VRS identity is still unresolved — they
		// are about to see (or already play in) matches for exactly this
		// team. Best effort: a failure here must not affect the poll that
		// was already successfully created above.
		for _, reqID := range pendingTeamMatches {
			if err := s.TeamMatch.AskChatHelpers(ctx, reqID, chatID, settings.Locale); err != nil {
				s.Log.Error("team match ask helpers failed", "chatId", chatID.Value, "requestId", reqID.String(), "error", err)
			}
		}
	}
	return nil
}

func (s *CompetitionSynchronization) observeGames(ctx context.Context, m competition.Match, games []competition.GameResult) {
	if len(games) == 0 {
		return
	}
	store, ok := s.Catalog.(interface {
		RecordGames(context.Context, competition.Match, []competition.GameResult) error
	})
	if !ok {
		return
	}
	detail, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := store.RecordGames(detail, m, games); err != nil && s.Log != nil {
		s.Log.Warn("optional game observations unavailable")
	}
}
