package app

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type pendingSettlementStore interface {
	SettlementDue(context.Context) (bool, error)
	QueueMatchSettlement(context.Context, common.MatchID, bool) error
	ClaimPendingSettlements(context.Context, int) ([]scoring.PendingSettlement, error)
	ClearPendingSettlement(context.Context, scoring.PendingSettlement) error
}

func settlementChanged(previous *competition.Match, current competition.Match) bool {
	if previous == nil || previous.Status != competition.MatchFinished || previous.Score == nil {
		return true
	}
	return previous.Format != current.Format ||
		settlementHash(*previous) != settlementHash(current) ||
		!sameOptionalTime(previous.ActualStartedAt, current.ActualStartedAt) ||
		teamBadge(previous.FirstTeam).TeamID != teamBadge(current.FirstTeam).TeamID ||
		teamBadge(previous.SecondTeam).TeamID != teamBadge(current.SecondTeam).TeamID
}

func sameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

const pendingSettlementBatch = 32

func (s *CompetitionSynchronization) observeSettlementWork(operation, result string, start time.Time, count int) {
	if s.Metrics != nil {
		s.Metrics.RecordBusiness(operation, result, time.Since(start), count)
	}
}

func (s *CompetitionSynchronization) RecoverMissingSettlements(ctx context.Context) {
	store, ok := s.Catalog.(interface {
		RecoverMissingSettlements(context.Context, int) (int, error)
	})
	if !ok {
		return
	}
	start := time.Now()
	count, err := store.RecoverMissingSettlements(ctx, pendingSettlementBatch)
	result := "success"
	if err != nil {
		result = "error"
		s.Log.Warn("settlement repair failed", "error", err)
	}
	s.observeSettlementWork("settlement_repair", result, start, count)
}

func (s *CompetitionSynchronization) RetryPendingSettlements(ctx context.Context) {
	store, ok := s.Catalog.(pendingSettlementStore)
	if !ok {
		return
	}
	// Only contend with deadline processing when a retry is due.
	start := time.Now()
	due, err := store.SettlementDue(ctx)
	if err != nil {
		s.observeSettlementWork("settlement_retry", "error", start, 0)
		s.Log.Warn("settlement queue check failed", "reason", common.OperationalFailure(err))
		return
	}
	if !due {
		s.observeSettlementWork("settlement_retry", "empty", start, 0)
		return
	}
	for i := 0; i < pendingSettlementBatch && ctx.Err() == nil; i++ {
		var wait time.Duration
		if i == 0 {
			wait = 750 * time.Millisecond
		}
		var more bool
		_, err := s.withMatchLock(ctx, "settlement_lock", wait, 125*time.Millisecond, func(ctx context.Context) error {
			var retryErr error
			more, retryErr = s.claimAndSettle(ctx, store, i == 0)
			return retryErr
		})
		if err != nil {
			s.Log.Warn("settlement retry failed", "error", err)
		}
		if !more {
			return
		}
	}
}

func (s *CompetitionSynchronization) deadlineNear(ctx context.Context) (bool, error) {
	if s.DeadlineChecks == nil {
		return false, nil
	}
	now := s.Clock.Now()
	if store, ok := s.DeadlineChecks.(interface {
		PollDeadlineNear(context.Context, time.Time, time.Time) (bool, error)
	}); ok {
		return store.PollDeadlineNear(ctx, now, now.Add(deadlineCheckLead))
	}
	return s.DeadlineChecks.PollDeadlineCheckPending(ctx, now, now.Add(deadlineCheckLead))
}

// During a dense deadline window, reserve one short slot for old, already closed polls.
func (s *CompetitionSynchronization) claimAndSettle(ctx context.Context, store pendingSettlementStore, first bool) (more bool, err error) {
	start := time.Now()
	result, count := "empty", 0
	defer func() {
		if err != nil {
			result = "error"
		}
		s.observeSettlementWork("settlement_retry", result, start, count)
	}()
	near, err := s.deadlineNear(ctx)
	if err != nil {
		return false, err
	}
	var items []scoring.PendingSettlement
	if near {
		result = "deadline"
		aged, ok := store.(interface {
			ClaimAgedClosedSettlement(context.Context) ([]scoring.PendingSettlement, error)
		})
		if !first || !ok {
			return false, nil
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Second)
		defer cancel()
		items, err = aged.ClaimAgedClosedSettlement(ctx)
	} else {
		items, err = store.ClaimPendingSettlements(ctx, 1)
	}
	if err != nil || len(items) == 0 {
		return false, err
	}
	result, count = "success", 1
	if near {
		result = "aged"
	}
	return !near, s.retryMatchSettlement(ctx, store, items[0])
}

func (s *CompetitionSynchronization) retryMatchSettlement(ctx context.Context, store pendingSettlementStore, item scoring.PendingSettlement) error {
	match, err := s.Catalog.FindMatch(ctx, item.MatchID)
	if err != nil {
		return err
	}
	if match != nil && match.Status == competition.MatchFinished && match.Score != nil {
		if err := s.closeAndSettleMatch(ctx, *match); err != nil {
			return err
		}
	}
	return store.ClearPendingSettlement(ctx, item)
}

func (s *CompetitionSynchronization) closeAndSettleMatch(ctx context.Context, match competition.Match) error {
	if s.PollClosures != nil {
		if err := s.PollClosures.QueuePollClosures(ctx, match); err != nil {
			return err
		}
		return s.settleFinishedMatch(ctx, match)
	}
	_, closeErr := s.Predictions.CloseForRunningMatch(ctx, match.ID)
	return errors.Join(closeErr, s.settleFinishedMatch(ctx, match))
}
