package chat

import (
	"context"

	"cybersport-predictor/internal/platform/common"
)

type SettingsTransaction interface {
	UpdateChatSettings(context.Context, common.ChatID, func(context.Context) error) error
}

// WithSettingsTransaction serializes compound writes for one chat.
func WithSettingsTransaction(ctx context.Context, store any, id common.ChatID, update func(context.Context) error) error {
	if transaction, ok := store.(SettingsTransaction); ok {
		return transaction.UpdateChatSettings(ctx, id, update)
	}
	return update(ctx)
}

type SettingsStore interface {
	Find(context.Context, common.ChatID) (*Settings, error)
	Save(context.Context, Settings) (Settings, error)
}

// ChangeSettings reads the latest settings under the write lock before applying a change.
func ChangeSettings(ctx context.Context, store SettingsStore, defaults Settings, change func(*Settings) bool) (Settings, error) {
	saved := defaults
	err := WithSettingsTransaction(ctx, store, defaults.ChatID, func(txCtx context.Context) error {
		current, err := store.Find(txCtx, defaults.ChatID)
		if err != nil {
			return err
		}
		if current != nil {
			saved = *current
		}
		if change(&saved) {
			saved, err = store.Save(txCtx, saved)
		}
		return err
	})
	return saved, err
}
