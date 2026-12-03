package app

import (
	"context"
	"errors"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
)

type pendingSettlementStore interface {
	QueueOpenPollSettlement(context.Context, common.MatchID) error
	ClaimPendingSettlements(context.Context) ([]common.MatchID, error)
	ClearPendingSettlement(context.Context, common.MatchID) error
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
