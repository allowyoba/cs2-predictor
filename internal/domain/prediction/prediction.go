// Package prediction holds the poll domain: creating a poll from a match,
// recording/withdrawing votes, and closing/cancelling/rescheduling polls.
package prediction

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// ErrPollMissingTelegramMessage marks an attempt to close/cancel a poll that
// was never sent to Telegram (no TelegramMessageID recorded) —
// distinguishable via errors.Is from any other Gateway failure.
var ErrPollMissingTelegramMessage = errors.New("poll has no telegram message id")

type PollStatus string

const (
	PollOpen      PollStatus = "OPEN"
	PollClosed    PollStatus = "CLOSED"
	PollCancelled PollStatus = "CANCELLED"
)

type Option struct {
	PersistentID string
	Index        int
	Score        competition.MatchScore
}

var ErrPollMessageGone = errors.New("telegram poll message unavailable")

type Poll struct {
	TelegramMessageMissing bool
	PointsMode             competition.PointsMode
	OddsMode               OddsMode
	OddsFinal              bool
	BotManagedDeadline     bool
	Odds                   *OddsSnapshot
	ID                     common.PollID
	ChatID                 common.ChatID
	MatchID                common.MatchID
	TopicID                *int64
	TelegramPollID         *string
	TelegramMessageID      *int64
	// StreamURL is the broadcast this poll's chat has already been given a
	// link to, empty until one has been announced. Closing a poll compares
	// the match's current broadcast against it so the same link is never
	// posted twice.
	StreamURL string
	Options   []Option
	Status    PollStatus
	ClosesAt  time.Time
	// FirstTeamID/SecondTeamID capture the team order shown when the poll was created.
	// Provider opponent order can change before settlement.
	//
	// Zero IDs mean a legacy poll has no anchor; keep its options as-is.
	// scoring.Service.Settle uses nonzero anchors to correct reversed order.
	FirstTeamID  common.TeamID
	SecondTeamID common.TeamID
}

type Vote struct {
	PollID      common.PollID
	UserID      common.UserID
	OptionIndex int
	Username    *string
	DisplayName string
	VotedAt     time.Time
}

// Repository is the persistence port. Votes are keyed by (pollID, userID) —
// one vote per user per poll, upserted on repeat SaveVote — and polls are
// keyed uniquely by (matchID, chatID) for FindByMatchAndChat-driven
// idempotent poll creation.
type Repository interface {
	FindPoll(ctx context.Context, id common.PollID) (*Poll, error)
	FindByTelegramPollID(ctx context.Context, telegramPollID string) (*Poll, error)
	FindByMatchAndChat(ctx context.Context, matchID common.MatchID, chatID common.ChatID) (*Poll, error)
	PollIDsForReschedule(ctx context.Context, matchID common.MatchID, closesAt, now time.Time) ([]common.PollID, error)
	PollsForMatch(ctx context.Context, matchID common.MatchID) ([]Poll, error)
	SavePoll(ctx context.Context, poll Poll) (Poll, error)
	PollIDsForMatchClosure(ctx context.Context, matchID common.MatchID, includeClosed bool) ([]common.PollID, error)
	OpenPollIDsDue(ctx context.Context, at time.Time) ([]common.PollID, error)
	Votes(ctx context.Context, pollID common.PollID) ([]Vote, error)
	// ChatParticipants lists everyone who has voted in this chat since the
	// given time — the people a reminder could plausibly be for. It is
	// deliberately activity-based: Telegram gives a bot no member list.
	ChatParticipants(ctx context.Context, chatID common.ChatID, since time.Time) ([]common.UserID, error)
	SaveVote(ctx context.Context, vote Vote) error
	RemoveVote(ctx context.Context, pollID common.PollID, userID common.UserID) error
}

type PollPublication struct {
	MatchID common.MatchID
	ChatID  common.ChatID
	TopicID *int64
}

type ReminderTarget struct {
	ChatID                common.ChatID
	ClosesAt              time.Time
	Link                  string
	ChatTitle             string
	FirstTeam, SecondTeam string
}

type ReminderPoll struct {
	ID       common.PollID
	ChatID   common.ChatID
	MatchID  common.MatchID
	ClosesAt time.Time
}

type SentPoll struct {
	OptionPersistentIDs []string
	PollID              string
	MessageID           int64
	TopicID             *int64
}

// Gateway is the Telegram side-effect port for sending/closing/cancelling a
// poll message.
type Gateway interface {
	Send(ctx context.Context, poll Poll) (SentPoll, error)
	Close(ctx context.Context, poll Poll) error
	Cancel(ctx context.Context, poll Poll) error
}
