package scoring

import (
	"time"

	"cs2predictor/internal/domain/competition"
)

type PlayoffMatch struct {
	Event     string
	Stage     string
	First     string
	Second    string
	StartsAt  *time.Time
	Predicted *competition.MatchScore
	Actual    *competition.MatchScore
	Points    *int
}
