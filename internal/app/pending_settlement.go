package app

import (
	"context"
	"errors"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
)

type pendingSettlementStore interface {
	QueueMatchSettlement(context.Context, common.MatchID, bool) error
	ClaimPendingSettlements(context.Context) ([]common.MatchID, error)
	ClearPendingSettlement(context.Context, common.MatchID) error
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

func (s *CompetitionSynchronization) retryPendingSettlements(ctx context.Context) {
	store, ok := s.Catalog.(pendingSettlementStore)
	if !ok {
		return
	}
	ids, err := store.ClaimPendingSettlements(ctx)
	if err != nil {
		s.Log.Error("claiming pending match settlements failed", "error", err)
		return
	}
	for _, id := range ids {
		if err := s.retryMatchSettlement(ctx, store, id); err != nil {
			s.Log.Warn("retrying match settlement failed", "matchId", id.Value, "error", err)
		}
	}
}

func (s *CompetitionSynchronization) retryMatchSettlement(ctx context.Context, store pendingSettlementStore, id common.MatchID) error {
	match, err := s.Catalog.FindMatch(ctx, id)
	if err != nil {
		return err
	}
	if match != nil && match.Status == competition.MatchFinished && match.Score != nil {
		if err := s.closeAndSettleMatch(ctx, *match); err != nil {
			return err
		}
	}
	return store.ClearPendingSettlement(ctx, id)
}

func (s *CompetitionSynchronization) closeAndSettleMatch(ctx context.Context, match competition.Match) error {
	_, closeErr := s.Predictions.CloseForRunningMatch(ctx, match.ID)
	if errors.Is(closeErr, prediction.ErrEarlyVoteReplay) {
		return closeErr
	}
	return errors.Join(closeErr, s.settleFinishedMatch(ctx, match))
}
