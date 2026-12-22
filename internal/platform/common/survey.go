package common

// SurveyClosure carries the option order received from Telegram. Only an
// admin reply identifies a source message as well as a poll ID.
type SurveyClosure struct {
	PollID      string
	Options     []string
	Counts      []int
	TotalVoters *int
	Multiple    bool
	ChatID      ChatID
	MessageID   int64
}
