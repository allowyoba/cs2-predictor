package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

const (
	deadlineCheckLead         = 20 * time.Second
	deadlineCheckTimeout      = 5 * time.Second
	deadlineCheckBatch        = 4
	deadlineSnapshotFreshness = 5 * time.Second
)

type PollScheduleQueue interface {
	QueuePollSchedules(context.Context, common.MatchID, time.Time) error
}

func pollScheduleChanged(old *competition.Match, next competition.Match) bool {
	if old == nil || (next.Status != competition.MatchNotStarted && next.Status != competition.MatchPostponed) {
		return false
	}
	changed := func(a, b *time.Time) bool {
		if a == nil || b == nil {
			return a != b
		}
		return a.UnixMicro() != b.UnixMicro()
	}
	return old.Status != next.Status || changed(old.ScheduledAt, next.ScheduledAt) || changed(old.ActualStartedAt, next.ActualStartedAt)
}

type DeadlineCheckStore interface {
	PollDeadlineCheckPending(ctx context.Context, now, horizon time.Time) (bool, error)
	PollDeadlineCurrent(context.Context, competition.MatchDeadlineCheck, time.Time) (bool, error)
	NotePollScheduleObserved(ctx context.Context, id common.MatchID, observedAfter time.Time) error
	ClaimPollDeadlineChecks(ctx context.Context, now, horizon time.Time, limit int) ([]competition.MatchDeadlineCheck, error)
	CompletePollDeadlineCheck(ctx context.Context, id common.MatchID, deadline time.Time) error
}

type MatchDeadlineProvider interface {
	MatchForDeadline(context.Context, competition.GameCode, string) (competition.Match, error)
}

func (s *CompetitionSynchronization) CheckPollDeadlines(ctx context.Context) {
	now := s.Clock.Now()
	pending, err := s.DeadlineChecks.PollDeadlineCheckPending(ctx, now, now.Add(deadlineCheckLead))
	if err != nil {
		s.Log.Warn("could not find polls needing a schedule check", "error", err)
		return
	}
	if !pending {
		return
	}
	// Do not hold the snapshot write lock during provider requests.
	s.guarded(ctx, "fetch-poll-deadlines", func(ctx context.Context) error {
		now := s.Clock.Now()
		checks, err := s.DeadlineChecks.ClaimPollDeadlineChecks(ctx, now, now.Add(deadlineCheckLead), deadlineCheckBatch)
		if err != nil {
			return err
		}

		return s.fetchDeadlineChecks(ctx, checks)
	})
}

func (s *CompetitionSynchronization) fetchDeadlineChecks(ctx context.Context, checks []competition.MatchDeadlineCheck) error {
	type response struct {
		check competition.MatchDeadlineCheck
		match competition.Match
		err   error
	}
	results := make(chan response, len(checks))
	observedAt := s.Clock.Now()
	for _, check := range checks {
		go func() {
			match, err := s.checkPollDeadline(ctx, check)
			results <- response{check, match, err}
		}()
	}
	// A slow request in the same batch must not delay an earlier deadline.
	for range checks {
		r := <-results
		if r.err != nil {
			s.Log.Warn("poll deadline check failed", "error", r.err)
			continue
		}
		wait := r.check.Deadline.Sub(s.Clock.Now())
		if wait <= 0 {
			continue
		}
		_, err := s.withMatchLock(ctx, "poll_deadline_lock", wait, 50*time.Millisecond, func(ctx context.Context) error {
			if !s.Clock.Now().Before(r.check.Deadline) {
				return nil
			}
			return s.applyCurrentDeadline(ctx, r.check, r.match, observedAt)
		})
		if err != nil {
			s.Log.Warn("could not apply poll deadline check", "error", err)
		}
	}
	return ctx.Err()
}

func (s *CompetitionSynchronization) applyCurrentDeadline(ctx context.Context, check competition.MatchDeadlineCheck, match competition.Match, observedAt time.Time) error {
	current, err := s.DeadlineChecks.PollDeadlineCurrent(ctx, check, observedAt)
	if err != nil || !current {
		return err
	}
	if err := s.DeadlineChecks.NotePollScheduleObserved(ctx, match.ID, observedAt); err != nil {
		return err
	}
	if err := s.applyDeadlineCheck(ctx, check, match); err != nil {
		return err
	}
	return s.DeadlineChecks.CompletePollDeadlineCheck(ctx, match.ID, check.Deadline)
}

func (s *CompetitionSynchronization) checkPollDeadline(ctx context.Context, check competition.MatchDeadlineCheck) (match competition.Match, resultErr error) {
	start := time.Now()
	defer func() {
		result := "success"
		if errors.Is(resultErr, competition.ErrProviderQuota) {
			result = "quota_exhausted"
		} else if resultErr != nil {
			result = "error"
		}
		s.Metrics.RecordCall("PANDASCORE", "poll_deadline", result, time.Since(start))
	}()
	timeout := min(deadlineCheckTimeout, check.Deadline.Sub(s.Clock.Now()))
	if timeout <= 0 {
		return competition.Match{}, context.DeadlineExceeded
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	match, err := s.DeadlineProvider.MatchForDeadline(requestCtx, check.Game, check.ExternalID)
	if err != nil {
		return competition.Match{}, err
	}
	if match.ID != check.MatchID || match.EventID != check.EventID {
		return competition.Match{}, fmt.Errorf("PandaScore match identity changed")
	}
	return match, nil
}

func (s *CompetitionSynchronization) applyDeadlineCheck(ctx context.Context, check competition.MatchDeadlineCheck, match competition.Match) error {
	if match.Status == competition.MatchNotStarted || match.Status == competition.MatchPostponed {
		if match.ActualStartedAt != nil || (match.Status == competition.MatchNotStarted && match.ScheduledAt == nil) {
			return nil
		}
		previous, err := s.Catalog.FindMatch(ctx, match.ID)
		if err != nil || previous == nil {
			return err
		}
		// The deadline lookup changes scheduling only. Catalog enrichment and
		// participant corrections belong to the full match sync.
		updated := *previous
		updated.ScheduledAt, updated.Status = match.ScheduledAt, match.Status
		if !pollScheduleChanged(previous, updated) && (updated.ScheduledAt == nil || updated.ScheduledAt.Equal(check.Deadline)) {
			return nil
		}
		_, err = s.saveMatchSnapshot(ctx, previous, updated)
		return err
	}
	return s.processMatch(ctx, match)
}

func (s *CompetitionSynchronization) notePollSchedule(ctx context.Context, match competition.Match) error {
	observedAfter, ok := ctx.Value(matchSnapshotStartKey{}).(time.Time)
	if !ok || s.DeadlineChecks == nil {
		return nil
	}
	now := s.Clock.Now()
	lead := match.ScheduledAt.Sub(now)
	if lead <= 0 || lead > deadlineCheckLead || now.Sub(observedAfter) >= deadlineSnapshotFreshness {
		return nil
	}
	return s.DeadlineChecks.NotePollScheduleObserved(ctx, match.ID, observedAfter)
}
