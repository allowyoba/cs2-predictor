package chat

import (
	"context"
	"time"

	"cybersport-predictor/internal/platform/common"
)

const MenuLifetime = 47 * time.Hour

type MenuMessage struct {
	ChatID       common.ChatID
	MessageID    int64
	Locale       common.LocaleCode
	LastActivity time.Time
	CreatedAt    time.Time
}

type MenuMessageStore interface {
	TrackMenu(ctx context.Context, message MenuMessage) error
	TouchMenu(ctx context.Context, chatID common.ChatID, messageID int64, now time.Time) error
	StaleMenus(ctx context.Context, before, now time.Time, limit int) ([]MenuMessage, error)
	DeferMenuCleanup(ctx context.Context, message MenuMessage, until time.Time) error
	ForgetMenu(ctx context.Context, message MenuMessage) error
}
