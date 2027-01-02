package app

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type MatchSnapshots interface {
	SnapshotSchedule(context.Context, int64) (competition.SnapshotSchedule, error)
	SaveSnapshotSchedule(context.Context, int64, competition.SnapshotSchedule) error
	BeginSnapshot(context.Context, time.Duration) (int64, error)
	PublishSnapshot(context.Context, int64, []byte) error
	ReadSnapshot(context.Context) (int64, []byte, int, error)
	CheckpointSnapshot(context.Context, int64, []byte) error
	FinishSnapshot(context.Context, int64, bool) error
}

type matchSnapshot struct {
	Version            int
	Started            time.Time
	Events, Incomplete []common.EventID
	Matches            []snapshotMatch
	Progress           *snapshotProgress `json:",omitempty"`
}

const snapshotCheckpointInterval = 16 * time.Second

// Keep the full batch for rollback to readers that ignore Progress.
type snapshotProgress struct {
	Done                int
	Last                common.MatchID
	Offers, Completions []common.EventID
}

func (s *CompetitionSynchronization) resumeSnapshot(ctx context.Context, b fetchedMatches, ordered []competition.Match, offers map[common.EventID]struct{}, completions map[common.EventID]competition.Event) (int, error) {
	if b.snapshot == nil || b.snapshot.Progress == nil {
		return 0, nil
	}
	p := b.snapshot.Progress
	if p.Done <= 0 || p.Done >= len(ordered) || ordered[p.Done-1].ID != p.Last {
		return 0, nil
	}
	for _, id := range p.Offers {
		offers[id] = struct{}{}
	}
	for _, id := range p.Completions {
		e, err := s.Catalog.FindEvent(ctx, id)
		if err != nil {
			return 0, err
		}
		if e != nil {
			completions[id] = *e
		}
	}
	return p.Done, nil
}

func (s *CompetitionSynchronization) checkpointMatches(ctx context.Context, b fetchedMatches, done int, last common.MatchID, offers map[common.EventID]struct{}, completions map[common.EventID]competition.Event) error {
	batch := *b.snapshot
	batch.Progress = &snapshotProgress{Done: done, Last: last, Offers: slices.Collect(maps.Keys(offers)), Completions: slices.Collect(maps.Keys(completions))}
	payload, err := json.Marshal(batch)
	if err != nil {
		return err
	}
	return s.Snapshots.CheckpointSnapshot(ctx, b.revision, payload)
}

// These fields are deliberately excluded from the public Match JSON.
type snapshotMatch struct {
	competition.Match
	Games            []competition.GameResult
	Venue            string
	Playoff          competition.PlayoffRound
	ScheduleObserved *time.Time
}

func (s *CompetitionSynchronization) publishMatches(ctx context.Context, rev int64, started time.Time, events []competition.Event, incomplete []common.EventID, matches []competition.Match) error {
	batch := matchSnapshot{Version: 1, Started: started, Incomplete: incomplete}
	for _, event := range events {
		batch.Events = append(batch.Events, event.ID)
	}
	for _, m := range matches {
		batch.Matches = append(batch.Matches, snapshotOf(m))
	}
	data, err := json.Marshal(batch)
	if err != nil {
		return err
	}
	return inTransaction(ctx, s.RunTx, func(ctx context.Context) error {
		if err := s.saveSchedule(ctx, rev, false); err != nil {
			return err
		}
		if err := s.Snapshots.PublishSnapshot(ctx, rev, data); err != nil {
			return err
		}
		return s.setMatchSnapshotsIncomplete(ctx, incomplete, true)
	})
}

func (s *CompetitionSynchronization) ApplyPendingMatches(ctx context.Context) {
	s.guarded(withPublicationReads(ctx), "apply-match-snapshots", func(ctx context.Context) error {
		// Contention is not an application attempt. Retry on the next queue tick.
		_, err := s.withMatchLock(ctx, "match_snapshot_lock", 0, 250*time.Millisecond, s.consumeMatches)
		return err
	})
}

func (s *CompetitionSynchronization) consumeMatches(ctx context.Context) error {
	rev, data, attempts, err := s.Snapshots.ReadSnapshot(ctx)
	if err != nil || rev == 0 {
		return err
	}
	batch, err := s.decodeSnapshot(ctx, data, attempts)
	if err != nil {
		return err
	}
	if attempts > 3 {
		err := inTransaction(ctx, s.RunTx, func(ctx context.Context) error {
			if err := s.setMatchSnapshotsIncomplete(ctx, batch.Events, true); err != nil {
				return err
			}
			return s.Snapshots.FinishSnapshot(ctx, rev, true)
		})
		return errors.Join(errors.New("match snapshot interrupted repeatedly, refresh required"), err)
	}
	matches := make([]competition.Match, len(batch.Matches))
	for i, item := range batch.Matches {
		matches[i] = item.restore()
	}
	var partial error
	if len(batch.Incomplete) > 0 {
		partial = &competition.PartialMatchFetchError{FailedEventIDs: batch.Incomplete, Cause: errors.New("incomplete provider snapshot")}
	}
	events := make([]competition.Event, len(batch.Events))
	for i, id := range batch.Events {
		events[i].ID = id
	}
	return s.applyFetched(ctx, fetchedMatches{revision: rev, snapshot: &batch, started: batch.Started, events: events, matches: matches, incomplete: batch.Incomplete, fetchErr: partial})
}

func (s *CompetitionSynchronization) decodeSnapshot(ctx context.Context, data []byte, attempts int) (matchSnapshot, error) {
	var batch matchSnapshot
	decodeErr := json.Unmarshal(data, &batch)
	if decodeErr == nil && batch.Version > 1 {
		return matchSnapshot{}, errors.New("newer match snapshot requires compatible consumer")
	}
	if decodeErr != nil || batch.Version != 1 || batch.Started.IsZero() || len(batch.Events) == 0 {
		if attempts <= 3 {
			return matchSnapshot{}, errors.New("invalid match snapshot")
		}
		// A partial decode cannot identify all affected subscriptions.
		events, err := s.subscribedEvents(ctx)
		if err != nil {
			return matchSnapshot{}, err
		}
		batch.Events = nil
		for _, event := range events {
			batch.Events = append(batch.Events, event.ID)
		}
	}
	return batch, nil
}

type fetchedMatches struct {
	revision      int64
	snapshot      *matchSnapshot
	started       time.Time
	events        []competition.Event
	matches       []competition.Match
	incomplete    []common.EventID
	fetchErr      error
	full          bool
	fetchDuration time.Duration
}

func (s *CompetitionSynchronization) finishFetched(ctx context.Context, b fetchedMatches, report matchSyncReport) error {
	if b.revision == 0 {
		return s.clearCompleteMatchSnapshots(ctx, b.events, b.incomplete, report)
	}
	return inTransaction(ctx, s.RunTx, func(ctx context.Context) error {
		var failed []common.EventID
		for id := range report.retries {
			failed = append(failed, id)
		}
		if err := s.setMatchSnapshotsIncomplete(ctx, failed, true); err != nil {
			return err
		}
		if err := s.clearCompleteMatchSnapshots(ctx, b.events, b.incomplete, report); err != nil {
			return err
		}
		return s.Snapshots.FinishSnapshot(ctx, b.revision, false)
	})
}

func (s *CompetitionSynchronization) applyFetched(ctx context.Context, b fetchedMatches) error {
	ctx = context.WithValue(ctx, matchSnapshotStartKey{}, b.started)
	start := time.Now()
	report, err := s.applyMatchSnapshot(ctx, b)
	duration := time.Since(start)
	s.Metrics.RecordBusiness("match_snapshot_apply", matchSyncStageResult(err, err == nil && report.failed > 0), duration, report.processed)
	if err != nil {
		if b.revision != 0 {
			return err
		}
		return s.recordMatchApplyFailure(report, b.incomplete, len(b.matches), b.fetchDuration, duration, err)
	}
	if err := s.finishFetched(ctx, b, report); err != nil {
		if b.revision == 0 {
			s.keepMatchSyncRetries(report.retries, b.incomplete)
		}
		return errors.Join(b.fetchErr, err)
	}
	if s.TeamMatch != nil {
		s.TeamMatch.FlushOperatorPings(ctx)
	}
	if b.revision == 0 && !s.recordMatchSyncProgress(b.started, b.full, &report, b.fetchErr) {
		return b.fetchErr
	}
	s.Metrics.SyncRuns.WithLabelValues("matches", matchSyncStageResult(nil, report.failed > 0 || b.fetchErr != nil)).Inc()
	s.Metrics.SyncEntities.WithLabelValues("matches").Observe(float64(len(b.matches)))
	s.Log.Info("global match snapshot synchronized", "events", len(b.events), "matches", len(b.matches), "failed", report.failed, "applyDuration", duration)
	if b.revision == 0 {
		return b.fetchErr
	}
	return nil
}

func (s *CompetitionSynchronization) beginScheduledSnapshot(ctx context.Context) (int64, error) {
	if s.Snapshots == nil {
		return 0, nil
	}
	rev, err := s.Snapshots.BeginSnapshot(ctx, s.MatchSyncTick())
	if err != nil || rev == 0 {
		return rev, err
	}
	state, err := s.Snapshots.SnapshotSchedule(ctx, rev)
	if err != nil {
		return 0, err
	}
	s.lastRegularMatchSync = state.Regular
	s.lastFullMatchSync = state.Full
	s.fullMatchSyncTimedOut = state.FullStarted
	s.matchSyncRetries = make(map[common.EventID]struct{}, len(state.Retry))
	for _, id := range state.Retry {
		s.matchSyncRetries[id] = struct{}{}
	}
	return rev, nil
}

func (s *CompetitionSynchronization) saveSchedule(ctx context.Context, rev int64, started bool) error {
	state := competition.SnapshotSchedule{Regular: s.lastRegularMatchSync, Full: s.lastFullMatchSync, FullStarted: started}
	for id := range s.matchSyncRetries {
		state.Retry = append(state.Retry, id)
	}
	return s.Snapshots.SaveSnapshotSchedule(ctx, rev, state)
}

func snapshotOf(m competition.Match) snapshotMatch {
	return snapshotMatch{m, m.GameResults, m.TournamentVenue, m.Round, m.PollScheduleObservedAt}
}
func (item snapshotMatch) restore() competition.Match {
	m := item.Match
	m.GameResults, m.TournamentVenue, m.Round, m.PollScheduleObservedAt = item.Games, item.Venue, item.Playoff, item.ScheduleObserved
	return m
}
