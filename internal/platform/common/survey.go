package common

import "time"

type SurveyCheck struct {
	PollID    string
	ChatID    ChatID
	MessageID int64
	Topic     *int64
	CloseDate int64
	Question  string
	StartedAt time.Time
}

// Store only a bounded reason when a message edit cannot confirm a result.
type SurveyCheckIssue string

const (
	SurveyCheckUnavailable SurveyCheckIssue = "unavailable"
	SurveyCheckMismatch    SurveyCheckIssue = "mismatch"
	SurveyCheckNotClosed   SurveyCheckIssue = "not_closed"
	SurveyCheckNoTally     SurveyCheckIssue = "no_tally"
	SurveyCheckTotals      SurveyCheckIssue = "totals"
)

func (i SurveyCheckIssue) Valid() bool {
	switch i {
	case SurveyCheckUnavailable, SurveyCheckMismatch, SurveyCheckNotClosed, SurveyCheckNoTally, SurveyCheckTotals:
		return true
	}
	return false
}

// Replies and checks of the original message also identify its destination.
type SurveyClosure struct {
	PollID      string
	Options     []string
	Counts      []int
	TotalVoters *int
	Multiple    bool
	ChatID      ChatID
	MessageID   int64
	FromCheck   bool
}

// SurveyReport contains the aggregate result and links within one managed group.
type SurveyReport struct {
	OpenUpdateSeen  bool
	ClosureIssue    string
	RecheckIssue    SurveyCheckIssue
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
