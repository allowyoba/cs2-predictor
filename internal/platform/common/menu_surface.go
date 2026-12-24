package common

import (
	"context"
	"encoding/json"
	"errors"
)

var ErrInvalidMenuAction = errors.New("invalid menu action")

// MenuSurface shares the bot's actions and permission checks with the Mini App.
type MenuSurface interface {
	Menu(ctx context.Context, userID UserID, locale LocaleCode, action MenuAction) (MenuView, error)
}
type MenuAction struct {
	ActorName     string  `json:"-"`
	ActorUsername *string `json:"-"`
	TopicID       *int64  `json:"topic_id,omitempty"`
	EventID       string  `json:"event_id,omitempty"`
	ChatID        *int64  `json:"chat_id,omitempty"`
	Callback      string  `json:"callback,omitempty"`
	Text          string  `json:"text,omitempty"`
	Prompt        string  `json:"prompt,omitempty"`
	Search        string  `json:"search,omitempty"`
}
type MenuView struct {
	Messages []json.RawMessage `json:"messages"`
}
