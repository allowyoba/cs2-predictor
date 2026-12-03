package scoring

import (
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

type ScheduledPrediction struct {
	MatchID   common.MatchID
	Game      competition.GameCode
	Event     string
	First     string
	Second    string
	StartsAt  time.Time
	MessageID *int64
	TopicID   *int64
}
