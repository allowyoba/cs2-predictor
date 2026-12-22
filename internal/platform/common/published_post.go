package common

import (
	"context"
	"encoding/json"
	"time"
)

// A grouped result stores only public fixture data, without votes or player names.
type ResultLine struct {
	Time      time.Time `json:"time"`
	First     string    `json:"first"`
	Second    string    `json:"second"`
	Score     string    `json:"score"`
	Format    string    `json:"format,omitempty"`
	Corrected bool      `json:"corrected,omitempty"`
	Minimal   bool      `json:"minimal,omitempty"`
}

type ResultGroupStore interface {
	PublishedPostStore
	ResultGroup(context.Context, PublishedPost) ([]PublishedPost, error)
}

type PublishedPost struct {
	ChatID    int64
	TopicID   int64
	Key       string
	MessageID int64
	Media     string
	Bucket    string
	Line      *ResultLine
	Replaces  int64
}

type PublishedPostStore interface {
	Delivery(context.Context, string) (json.RawMessage, error)
	FindPost(context.Context, PublishedPost) (PublishedPost, error)
	SavePostDelivery(context.Context, string, PublishedPost) error
}
