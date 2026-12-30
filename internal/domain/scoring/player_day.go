package scoring

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type PlayerDay struct {
	Standing                          UserStanding
	PointsToday, SettledToday, Streak int
	Open                              []PendingPoll
	Waiting                           []ActivePrediction
	Results                           []DayResult
}

type DayResult struct {
	Consensus           *PollConsensus
	First, Second       string
	Predicted, Actual   competition.MatchScore
	Points, Same, Total int
	Corrected           bool
}

type PlayerDayReader interface {
	PlayerGroups(context.Context, common.UserID, time.Time) ([]common.ChatID, error)
	PlayerDay(context.Context, common.UserID, common.ChatID, time.Time, *time.Location, int) (PlayerDay, error)
}

const PlayerPageSize = 3
