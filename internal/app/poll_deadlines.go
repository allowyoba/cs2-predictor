package app

import (
	"context"
	"encoding/json"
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
		s.Log.Warn("could not find polls needing a schedule check", "reason", common.OperationalFailure(err))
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
			s.Log.Warn("poll deadline check failed", "reason", common.OperationalFailure(r.err))
			continue
		}
		if err := s.deliverDeadline(ctx, r.check, r.match, observedAt); err != nil {
			s.Log.Warn("poll deadline handoff failed", "reason", common.OperationalFailure(err))
		}
	}
	return ctx.Err()
}

func (s *CompetitionSynchronization) applyCurrentDeadline(ctx context.Context, check competition.MatchDeadlineCheck, match competition.Match, observedAt time.Time) error {
	var react func(context.Context) error
	err := inTransaction(ctx, s.RunTx, func(tx context.Context) error {
		current, err := s.DeadlineChecks.PollDeadlineCurrent(tx, check, observedAt)
		if err != nil {
			return err
		}
		if current {
			if err := s.DeadlineChecks.NotePollScheduleObserved(tx, match.ID, observedAt); err != nil {
				return err
			}
			if match.Status == competition.MatchNotStarted || match.Status == competition.MatchPostponed {
				if err := s.applyDeadlineCheck(tx, check, match); err != nil {
					return err
				}
			} else {
				previous, err := s.Catalog.FindMatch(tx, match.ID)
				if err != nil {
					return err
				}
				saved, games, err := s.saveReconciledMatch(tx, previous, match)
				if err != nil {
					return err
				}
				react = func(ctx context.Context) error { return s.reactToSavedMatch(ctx, saved, previous, games) }
			}
			if err := s.DeadlineChecks.CompletePollDeadlineCheck(tx, match.ID, check.Deadline); err != nil {
				return err
			}
		}
		if s.DeadlineResponses != nil {
			return s.DeadlineResponses.AckDeadlineResponse(tx, check)
		}
		return nil
	})
	// Compact may contact Telegram only after the schedule and acknowledgement commit.
	if err != nil || react == nil {
		return err
	}
	return react(ctx)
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

type DeadlineResponses interface {
	QueueDeadlineResponse(context.Context, competition.DeadlineResponse) error
	ClaimDeadlineResponses(context.Context, int) ([]competition.DeadlineResponse, error)
	AckDeadlineResponse(context.Context, competition.MatchDeadlineCheck) error
}

type deadlinePayload struct {
	Version int
	Match   snapshotMatch
}

func (s *CompetitionSynchronization) deliverDeadline(ctx context.Context, check competition.MatchDeadlineCheck, m competition.Match, observed time.Time) error {
	if !s.Clock.Now().Before(check.Deadline) {
		return nil
	}
	if s.DeadlineResponses == nil {
		return s.applyBeforeDeadline(ctx, check, m, observed)
	}
	data, err := json.Marshal(deadlinePayload{Version: 1, Match: snapshotOf(m)})
	if err != nil {
		return err
	}
	err = s.DeadlineResponses.QueueDeadlineResponse(ctx, competition.DeadlineResponse{Check: check, ObservedAt: observed, Payload: data})
	if err == nil && s.DeadlineReady != nil {
		s.DeadlineReady(ctx)
	}
	return err
}

func (s *CompetitionSynchronization) ApplyDeadlineResponses(ctx context.Context) {
	items, err := s.DeadlineResponses.ClaimDeadlineResponses(ctx, deadlineCheckBatch)
	if err != nil {
		s.Log.Warn("deadline response claim failed", "reason", common.OperationalFailure(err))
		return
	}
	for _, item := range items {
		if err := s.consumeDeadline(ctx, item); err != nil {
			s.Log.Warn("deadline response application failed", "reason", common.OperationalFailure(err))
		}
	}
}

func (s *CompetitionSynchronization) consumeDeadline(ctx context.Context, item competition.DeadlineResponse) error {
	var data deadlinePayload
	if err := json.Unmarshal(item.Payload, &data); err != nil || data.Version != 1 {
		return errors.New("invalid deadline response")
	}
	m := data.Match.restore()
	if m.ID != item.Check.MatchID || m.EventID != item.Check.EventID || item.ObservedAt.IsZero() {
		return errors.New("deadline response identity mismatch")
	}
	return s.applyBeforeDeadline(ctx, item.Check, m, item.ObservedAt)
}

func (s *CompetitionSynchronization) applyBeforeDeadline(ctx context.Context, check competition.MatchDeadlineCheck, m competition.Match, observed time.Time) error {
	wait := check.Deadline.Sub(s.Clock.Now())
	if wait <= 0 {
		return nil
	}
	_, err := s.withMatchLock(ctx, "poll_deadline_lock", wait, 50*time.Millisecond, func(ctx context.Context) error {
		if !s.Clock.Now().Before(check.Deadline) {
			return nil
		}
		return s.applyCurrentDeadline(ctx, check, m, observed)
	})
	return err
}
