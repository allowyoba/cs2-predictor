package common

import "time"

// DeliveryHealth contains counts only. Times and samples refer to the same snapshot.
type DeliveryHealth struct {
	At                                                            time.Time
	Votes, MissingVotes, MismatchedVotes, AwardErrors, StuckVotes int
	Missing, Published, Late, Overdue                             int
	Pending, Lost, Review, Archived                               int
	OldestSeconds                                                 float64
	DetectionSamples, DeliverySamples                             int
	DetectionP95, DeliveryP95                                     float64
	Ready, Held, Retry, Deferred, Confirmed, Uncertain            int
}

type DeliveryIssue struct {
	At                          time.Time
	First, Second, Reason, Link string
}
