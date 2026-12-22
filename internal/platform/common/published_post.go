package common

import (
	"context"
	"encoding/json"
)

// PublishedPost is an editable Telegram message. No message content is retained.
type PublishedPost struct {
	ChatID    int64
	TopicID   int64
	Key       string
	MessageID int64
	Media     string
}

type PublishedPostStore interface {
	Delivery(context.Context, string) (json.RawMessage, error)
	FindPost(context.Context, PublishedPost) (PublishedPost, error)
	SavePostDelivery(context.Context, string, PublishedPost) error
}
