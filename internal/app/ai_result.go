package app

import (
	"context"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type aiResultReader interface {
	AIForecast(context.Context, common.PollID) (*common.AIForecast, error)
	AIComparisons(context.Context, common.ChatID, scoring.StatsPeriod) (*common.AIStandings, error)
}

func (s *ResultSettlementService) enrichAIResult(ctx context.Context, poll prediction.Poll, eventID common.EventID, n *common.MatchResultNotification) error {
	reader, ok := s.scoringRepo.(aiResultReader)
	if !ok {
		return nil
	}
	readForecast := reader.AIForecast
	if aligned, ok := s.scoringRepo.(interface {
		AIForecastForPollOrder(context.Context, common.PollID) (*common.AIForecast, error)
	}); ok {
		readForecast = aligned.AIForecastForPollOrder
	}
	forecast, err := readForecast(ctx, poll.ID)
	if err != nil {
		return err
	}
	n.AI = forecast
	comparisons, err := reader.AIComparisons(ctx, poll.ChatID, scoring.AllTime())
	if err != nil {
		return err
	}
	eventComparisons, err := reader.AIComparisons(ctx, poll.ChatID, scoring.ForEvent(eventID))
	if err != nil {
		return err
	}
	if eventComparisons.Summary.Predictions > 0 {
		n.AIBenchmark = &eventComparisons.Summary
	}
	for i := range n.Standings {
		row := &n.Standings[i]
		if row.AI == nil {
			continue
		}
		row.AI.Delta = 0
		row.AI.Common = 0
		if comparison := comparisons.Users[common.UserID{Value: row.UserID}]; comparison != nil {
			row.AI.Delta = comparison.Delta
			row.AI.Common = comparison.Common
		}
	}
	return nil
}
