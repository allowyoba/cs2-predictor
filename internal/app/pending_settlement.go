package app

import (
	"context"
	"errors"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

type pendingSettlementStore interface {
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
	for i := 0; i < pendingSettlementBatch && ctx.Err() == nil; i++ {
		start := time.Now()
		var claimed bool
		acquired, err := s.Lock.Execute(ctx, "cs2predictor:"+matchSyncLock, func(ctx context.Context) error {
			s.observeSettlementWork("settlement_lock", "success", start, 0)
			var retryErr error
			claimed, retryErr = s.claimAndSettle(ctx, store)
			return retryErr
		})
		if !acquired {
			result := "lock_busy"
			if err != nil {
				result = "error"
			}
			s.observeSettlementWork("settlement_lock", result, start, 0)
		}
		if err != nil {
			s.Log.Warn("settlement retry failed", "error", err)
		}
		if !claimed {
			return
		}
	}
}

// Release the snapshot lock between matches so urgent deadline checks can run.
func (s *CompetitionSynchronization) claimAndSettle(ctx context.Context, store pendingSettlementStore) (claimed bool, err error) {
	start := time.Now()
	result, count := "empty", 0
	defer func() {
		if err != nil {
			result = "error"
		}
		s.observeSettlementWork("settlement_retry", result, start, count)
	}()
	if s.DeadlineChecks != nil {
		now := s.Clock.Now()
		pending, checkErr := s.DeadlineChecks.PollDeadlineCheckPending(ctx, now, now.Add(deadlineCheckLead))
		if checkErr != nil || pending {
			result = "deadline"
			return false, checkErr
		}
	}
	items, err := store.ClaimPendingSettlements(ctx, 1)
	if err != nil || len(items) == 0 {
		return false, err
	}
	result, count = "success", 1
	return true, s.retryMatchSettlement(ctx, store, items[0])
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
	_, closeErr := s.Predictions.CloseForRunningMatch(ctx, match.ID)
	return errors.Join(closeErr, s.settleFinishedMatch(ctx, match))
}
