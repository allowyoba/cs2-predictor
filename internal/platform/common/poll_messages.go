package common

import (
	"context"
	"time"
)

const PollMessagePin = "PIN"
const PollMessageUnpin = "UNPIN"

const PollMessageAI = "AI_FORECAST"
const PollMessageGIF = "GIF_CARD"
const PollMessageStream = "STREAM_LINK"
const PollMessageSchedule = "SCHEDULE"
const PollScheduleEvent = "telegram.poll-schedule"

type PollMessageNotification struct {
	ChatID int64  `json:"chatId"`
	PollID string `json:"pollId"`
}
type PollMessage struct {
	QueuedAt       time.Time
	TelegramPollID string
	VotingClosed   bool
	ScheduledAt    *time.Time
	MatchStatus    string
	StreamURL      string
	StreamLanguage string
	StreamLocale   LocaleCode
	PollID         PollID
	MatchID        MatchID
	ChatID         ChatID
	ReplyID        int64
	TopicID        *int64
	Locale         LocaleCode
	Timezone       string
	First, Second  string
	Forecast       *AIForecast
	MessageID      *int64
}
type PollMessageStore interface {
	PollMessage(context.Context, PollID, string, time.Time) (*PollMessage, error)
	MarkPollMessageDelivered(context.Context, PollMessage, string, int64) error
}
