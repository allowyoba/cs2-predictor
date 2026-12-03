package app

import (
	"context"
	"errors"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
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
	return previous.Format.ExactPoints() != current.Format.ExactPoints() ||
		settlementHash(*previous) != settlementHash(current) ||
		!sameSettlementStart(previous.ActualStartedAt, current.ActualStartedAt) ||
		teamBadge(previous.FirstTeam).TeamID != teamBadge(current.FirstTeam).TeamID ||
		teamBadge(previous.SecondTeam).TeamID != teamBadge(current.SecondTeam).TeamID
}

func sameSettlementStart(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

const pendingSettlementBatch = 32

func (s *CompetitionSynchronization) RetryPendingSettlements(ctx context.Context) {
	store, ok := s.Catalog.(pendingSettlementStore)
	if !ok {
		return
	}
	for i := 0; i < pendingSettlementBatch && ctx.Err() == nil; i++ {
		claimed := false
		// Hold the snapshot lock for a single match so the stored result stays current.
		s.guarded(ctx, matchSyncLock, func(ctx context.Context) error {
			item, err := s.claimSettlementRetry(ctx, store)
			if err != nil || item == nil {
				return err
			}
			claimed = true
			if err := s.retryMatchSettlement(ctx, store, *item); err != nil {
				s.Log.Warn("retrying match settlement failed", "matchId", item.MatchID.Value, "error", err)
			}
			return nil
		})
		if !claimed {
			return
		}
	}
}

func (s *CompetitionSynchronization) claimSettlementRetry(ctx context.Context, store pendingSettlementStore) (*scoring.PendingSettlement, error) {
	if s.DeadlineChecks != nil {
		now := s.Clock.Now()
		pending, err := s.DeadlineChecks.PollDeadlineCheckPending(ctx, now, now.Add(deadlineCheckLead))
		if err != nil || pending {
			return nil, err
		}
	}
	items, err := store.ClaimPendingSettlements(ctx, 1)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return &items[0], nil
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
	if errors.Is(closeErr, prediction.ErrEarlyVoteReplay) {
		return closeErr
	}
	return errors.Join(closeErr, s.settleFinishedMatch(ctx, match))
}
