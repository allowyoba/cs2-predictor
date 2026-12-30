package subscription

import (
	"context"
	"cybersport-predictor/internal/platform/common"
)

type Favorite struct {
	Team       common.TeamID
	Game       string
	Name       string
	Saved      bool
	Subscribed bool
}

type ReminderMode string

const (
	RemindersOff       ReminderMode = "off"
	RemindersAll       ReminderMode = "all"
	RemindersFavorites ReminderMode = "favorites"
	FavoritePageSize                = 6
)

// Favorites are personal. Only TargetRepository changes group subscriptions.
type FavoriteRepository interface {
	TeamList(context.Context, common.UserID, common.ChatID, int) ([]Favorite, bool, error)
	TeamChoice(context.Context, common.UserID, common.ChatID, common.TeamID) (*Favorite, error)
	SaveFavorite(context.Context, common.UserID, common.TeamID, bool) error
	ReminderMode(context.Context, common.UserID) (ReminderMode, error)
	SetReminderMode(context.Context, common.UserID, ReminderMode) error
}
