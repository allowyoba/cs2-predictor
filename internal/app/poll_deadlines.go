package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

const (
	deadlineCheckLead         = 20 * time.Second
	deadlineCheckTimeout      = 5 * time.Second
	deadlineCheckBatch        = 4
	deadlineSnapshotFreshness = 5 * time.Second
)

type DeadlineCheckStore interface {
	PollDeadlineCheckPending(ctx context.Context, now, horizon time.Time) (bool, error)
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
	// Serialize deadline checks with snapshot writes, while bulk reads can run alongside them.
	s.guarded(ctx, matchSyncLock, func(ctx context.Context) error {
		now := s.Clock.Now()
		checks, err := s.DeadlineChecks.ClaimPollDeadlineChecks(ctx, now, now.Add(deadlineCheckLead), deadlineCheckBatch)
		if err != nil {
			return err
		}

		results := make([]competition.Match, len(checks))
		observedAt := s.Clock.Now()
		var pending sync.WaitGroup
		for i, check := range checks {
			pending.Go(func() {
				match, err := s.checkPollDeadline(ctx, check)
				if err != nil {
					s.Log.Warn("poll deadline check failed", "matchId", check.MatchID.Value, "error", err)
					return
				}
				results[i] = match
			})
		}
		pending.Wait()

		for i, match := range results {
			if match.ExternalID == "" {
				continue
			}
			if err := s.DeadlineChecks.NotePollScheduleObserved(ctx, match.ID, observedAt); err != nil {
				s.Log.Warn("could not record poll deadline observation", "matchId", match.ID.Value, "error", err)
				continue
			}
			if err := s.applyDeadlineCheck(ctx, checks[i], match); err != nil {
				s.Log.Warn("could not apply poll deadline check", "matchId", match.ID.Value, "error", err)
				continue
			}
			if err := s.DeadlineChecks.CompletePollDeadlineCheck(ctx, match.ID, checks[i].Deadline); err != nil {
				s.Log.Warn("could not complete poll deadline check", "matchId", match.ID.Value, "error", err)
			}
		}
		return nil
	})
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
		if !s.hasPollSchedule(match) || match.ScheduledAt.Equal(check.Deadline) {
			return nil
		}
		previous, err := s.Catalog.FindMatch(ctx, match.ID)
		if err != nil || previous == nil {
			return err
		}
		// The deadline lookup changes scheduling only. Catalog enrichment and
		// participant corrections belong to the full match sync.
		previous.ScheduledAt, previous.Status = match.ScheduledAt, match.Status
		_, err = s.saveMatchSnapshot(ctx, nil, *previous)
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
