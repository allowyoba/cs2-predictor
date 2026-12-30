package app

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func majorFinalEnabled(ctx context.Context, store scoring.MajorFinalStore, chatID common.ChatID, eventID common.EventID) (bool, error) {
	if store == nil {
		return false, nil
	}
	return store.MajorFinalEnabled(ctx, chatID, eventID)
}

func finalMVPs(standings []scoring.UserStanding) []common.UserID {
	var winners []common.UserID
	for _, standing := range standings {
		if standing.Rank == 1 && standing.Points > 0 {
			winners = append(winners, standing.UserID)
		}
	}
	return winners
}

func (s *EventCompletionService) finalCompletionBoard(ctx context.Context, event competition.Event, chatID common.ChatID) ([]scoring.UserStanding, bool, error) {
	on, err := majorFinalEnabled(ctx, s.MajorFinal, chatID, event.ID)
	if err != nil || !on || event.Status == competition.EventCancelled {
		return nil, false, err
	}
	if event.Status != competition.EventFinished {
		return nil, true, nil
	}
	ready, err := s.MajorFinal.MajorFinalReady(ctx, chatID, event.ID)
	if err != nil || !ready {
		return nil, true, err
	}
	rows, err := s.scoringRepo.Leaderboard(ctx, chatID, scoring.ForMajorFinal(event.ID))
	if rows == nil {
		rows = []scoring.UserStanding{}
	}
	return rows, false, err
}

func (s *ResultSettlementService) matchBoardsBefore(ctx context.Context, chatID common.ChatID, eventID common.EventID, final bool) (_ []scoring.UserStanding, _ []scoring.UserStanding, resultErr error) {
	start := time.Now()
	defer func() { s.observeSettlementBoard("settlement_board_before", start, resultErr) }()
	if final {
		if err := s.scoringRepo.LockEventCompletion(ctx, chatID, eventID); err != nil {
			return nil, nil, err
		}
	}
	read := s.scoringRepo.Leaderboard
	if repo, ok := s.scoringRepo.(interface {
		SettlementRanks(context.Context, common.ChatID, scoring.StatsPeriod) ([]scoring.UserStanding, error)
	}); ok {
		read = repo.SettlementRanks
	}
	all, err := read(ctx, chatID, scoring.ForEvent(eventID))
	if err != nil || !final {
		return all, nil, err
	}
	rows, err := read(ctx, chatID, scoring.ForMajorFinal(eventID))
	return all, rows, err
}

func (s *ResultSettlementService) observeSettlementBoard(operation string, start time.Time, err error) {
	if s.Metrics == nil {
		return
	}
	result := "success"
	if err != nil {
		result = "error"
	}
	s.Metrics.RecordBusiness(operation, result, time.Since(start), 0)
}
