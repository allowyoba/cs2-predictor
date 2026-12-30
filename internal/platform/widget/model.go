// Package widget contains persisted, versioned snapshots for Telegram widgets.
package widget

import (
	"context"
	"cybersport-predictor/internal/domain/scoring"
	"time"
)

type Row struct {
	UserID       int64  `json:"user_id"`
	Name         string `json:"name"`
	Rank         int    `json:"rank"`
	PreviousRank *int   `json:"previous_rank,omitempty"`
	Points       int    `json:"points"`
	Correct      int    `json:"correct"`
	Predictions  int    `json:"predictions"`
	Exact        int    `json:"exact"`
	Medals       int    `json:"medals"`
	Link         string `json:"link,omitempty"`
	Note         string `json:"note,omitempty"`
}
type Panel struct {
	Title string `json:"title"`
	Rows  []Row  `json:"rows"`
}
type View struct {
	MinPredictions int                 `json:"min_predictions"`
	Kind           string              `json:"kind"`
	Animations     bool                `json:"animations"`
	Order          string              `json:"order"`
	Title          string              `json:"title"`
	Locale         string              `json:"locale"`
	Panels         []Panel             `json:"panels"`
	Period         scoring.StatsPeriod `json:"period"`
}
type Session struct {
	ID           string
	SourceChatID int64
	TargetChatID int64
	OwnerID      int64
	MessageID    int64
	ExpiresAt    time.Time
	View         View
}
type Store interface {
	Save(context.Context, Session) error
	Sent(context.Context, string, int64) error
	Find(context.Context, string) (*Session, error)
}
