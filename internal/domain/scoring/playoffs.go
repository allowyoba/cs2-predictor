package scoring

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type PlayoffEvent struct {
	ID   common.EventID
	Name string
	Game competition.GameCode
}

type PlayoffScope struct {
	User  common.UserID
	Game  competition.GameCode
	Chat  *common.ChatID
	Event common.EventID
	Now   time.Time
}

type PlayoffBoard struct {
	Events   []PlayoffEvent
	Selected common.EventID
	Matches  []PlayoffMatch
	Final    *FinalPrediction
}

type PlayoffReader interface {
	PlayoffBoard(context.Context, PlayoffScope) (PlayoffBoard, error)
}

type PlayoffMatch struct {
	Stage             string
	Round             competition.PlayoffRound
	Event             string
	Format            competition.SeriesFormat
	First, Second     string
	StartsAt          *time.Time
	Predicted, Actual *competition.MatchScore
	Points            *int
	PollURL           string
	ClosesAt          *time.Time
	Corrected         bool
}
