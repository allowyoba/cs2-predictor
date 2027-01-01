package common

import (
	"context"
	"time"
)

type TopicSchedule struct {
	PublishedPost
	Digest     string
	Enabled    bool
	LeaseUntil *time.Time
}

type TopicScheduleStore interface {
	TopicSchedule(context.Context, int64, int64) (TopicSchedule, error)
	SaveTopicSchedule(context.Context, TopicSchedule, time.Time) error
	DueTopicSchedules(context.Context, time.Time) ([]TopicSchedule, error)
}
