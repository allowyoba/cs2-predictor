package common

import "time"

type DigestJob struct {
	ChatID   ChatID
	TopicID  *int64
	Kind     string
	Key      string
	Revision int64
	From     time.Time
	Until    time.Time
}
