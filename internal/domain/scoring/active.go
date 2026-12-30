package scoring

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// Predictions that haven't been settled yet.
//
// Everything else in this package is about what already happened. This is
// the other half of somebody's record: the polls they have answered whose
// matches haven't been played, which is what a person wants to
// see when they open the app on a match day.

type PriceRow struct {
	Score  string `json:"score"`
	Model  string `json:"model,omitempty"`
	Market string `json:"market,omitempty"`
}

type PollPrices struct {
	Rows   []PriceRow `json:"price_rows,omitempty"`
	Source string     `json:"price_source,omitempty"`
	// Keep the text fields for existing Mini App sessions.
	MarketPrices string `json:"market_prices,omitempty"`
	ModelPrices  string `json:"model_prices,omitempty"`
}

// ActivePrediction is one vote on a match still to come.
type ActivePrediction struct {
	PointsMode             competition.PointsMode
	Format                 competition.SeriesFormat
	Consensus              *PollConsensus
	SameChoice, TotalVotes int
	PollPrices
	Live          bool
	Status        competition.MatchStatus
	PollID        common.PollID
	PollMessageID *int64
	VotingOpen    bool
	PollClosed    bool // An open poll can temporarily be unavailable during rescheduling.
	PollTopicID   *int64
	ChatID        common.ChatID
	ChatTitle     string
	Game          competition.GameCode
	EventName     string
	// ScheduledAt is nil for a match whose time the provider hasn't
	// published yet — a real state, not a missing value, and one the
	// screen says out loud rather than guessing at.
	ScheduledAt    *time.Time
	FirstTeamName  string
	SecondTeamName string
	PredictedScore competition.MatchScore
	// StreamURL is the broadcast to watch it on, empty when none is
	// published. Taken in the chat's own preferred language.
	StreamURL string
	// ClosesAt is when the poll stops accepting answers.
	ClosesAt time.Time
}

// ActivePredictionsMax bounds the read: a person with predictions on more
// matches than this is looking at a schedule, not a list.
const ActivePredictionsMax = 50

// EventMedal is one placing the bot awarded: which tournament, in which
// chat, and when.
//
// A bare count answers "how many medals do I have" and nothing else. The
// question somebody has in front of a trophy shelf is which
// tournament each one is for — a gold in a four-person chat's minor and a
// gold in a Major aren't the same object, and a number that adds them
// together describes neither.
type EventMedal struct {
	ChatID    common.ChatID
	ChatTitle string
	EventName string
	Game      competition.GameCode
	// Place is 1, 2 or 3.
	Place     int
	AwardedAt time.Time
}

// ActiveRepository reads the not-yet-settled half of somebody's record,
// and the medals they have won per chat.
type ActiveRepository interface {
	// ActivePredictions lists this person's votes on matches that haven't
	// been played yet, soonest first.
	ActivePredictions(ctx context.Context, userID common.UserID, limit int) ([]ActivePrediction, error)
	// UserMedals lists this person's tournament placings, newest first —
	// the medals already awarded by the bot, not a score recomputed here.
	UserMedals(ctx context.Context, userID common.UserID) ([]EventMedal, error)
}

// PendingPoll is a candidate for the private dashboard, subject to a live membership check.
type PendingPoll struct {
	ChatID                   common.ChatID
	ChatTitle, First, Second string
	ClosesAt                 time.Time
	MessageID                int64
	TopicID                  *int64
}

// OpenPrediction is an unanswered poll for an already active participant.
type OpenPrediction struct {
	PollPrices
	PointsMode competition.PointsMode
	PendingPoll
	Event  string
	Game   competition.GameCode
	Format competition.SeriesFormat
}

// VotingDeadline excludes stale poll times while a schedule change is being applied.
func (a ActivePrediction) VotingDeadline() time.Time {
	if a.ScheduledAt == nil || !a.ScheduledAt.Equal(a.ClosesAt) {
		return time.Time{}
	}
	return a.ClosesAt
}

func (a ActivePrediction) IsLive() bool { return a.Live || a.Status == competition.MatchRunning }

func (a ActivePrediction) CanChangeVote(now time.Time) bool {
	return a.VotingOpen && !a.PollClosed && !a.IsLive() && now.Before(a.VotingDeadline())
}
