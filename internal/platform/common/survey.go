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

// SurveyReport contains the aggregate result and links within one managed group.
type SurveyReport struct {
	OpenUpdateSeen  bool
	ClosureIssue    string
	Question        string
	Options         []string
	Counts          []int
	TotalVoters     *int
	MessageID       int64
	ResultMessageID int64
	Topic           *int64
	CloseDate       int64
	Completed       bool
	Delivered       bool
	Archived        bool
}
