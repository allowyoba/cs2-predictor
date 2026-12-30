package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func (h *UpdateHandler) trackMenu(ctx context.Context, chatID common.ChatID, raw json.RawMessage, keyboard *InlineKeyboard) {
	if surfaceFrom(ctx) != nil || h.MenuMessages == nil || chatID.Value == 0 || keyboard == nil {
		return
	}
	var message Message
	if json.Unmarshal(raw, &message) != nil || message.MessageID <= 0 {
		return
	}
	locale := common.LocaleRU
	if chatID.Value > 0 {
		locale = h.userLocale(ctx, common.UserID(chatID))
	} else if settings, err := h.Chats.Find(ctx, chatID); err == nil && settings != nil {
		locale = settings.Locale
	}
	if err := h.MenuMessages.TrackMenu(ctx, chat.MenuMessage{ChatID: chatID, MessageID: message.MessageID, Locale: locale, LastActivity: h.Clock.Now(), CreatedAt: h.Clock.Now()}); err != nil {
		loggerFrom(ctx, h.Log).Warn("menu tracking failed", "error", err)
	}
}

func (h *UpdateHandler) touchMenu(ctx context.Context, chatID common.ChatID, messageID int64) {
	if surfaceFrom(ctx) != nil || h.MenuMessages == nil || chatID.Value == 0 {
		return
	}
	if err := h.MenuMessages.TouchMenu(ctx, chatID, messageID, h.Clock.Now()); err != nil {
		loggerFrom(ctx, h.Log).Warn("menu activity save failed", "error", err)
	}
}

type MenuCleanup struct {
	Store  chat.MenuMessageStore
	Client *Client
	Texts  *Texts
	Clock  common.Clock
	Lock   common.ClusterLock
	Log    *slog.Logger
}

// Delete before Telegram's 48-hour deadline; close menus missed during downtime.
func (c *MenuCleanup) Dispatch(ctx context.Context) {
	_, err := c.Lock.Execute(ctx, "cs2predictor:menu-cleanup", func(ctx context.Context) error {
		now := c.Clock.Now()
		messages, err := c.Store.StaleMenus(ctx, now.Add(-chat.MenuLifetime), now, 100)
		if err != nil {
			return err
		}
		for _, m := range messages {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := c.close(common.WithQueuedDelivery(ctx), m); err != nil {
				until := c.Clock.Now().Add(30 * time.Minute)
				var deferred *common.DeferredError
				if errors.As(err, &deferred) && deferred.Until.After(until) {
					until = deferred.Until
				}
				if saveErr := c.Store.DeferMenuCleanup(ctx, m, until); saveErr != nil {
					err = errors.Join(err, saveErr)
				}
				c.Log.Warn("menu cleanup failed", "error", err)
			}
		}
		return nil
	})
	if err != nil {
		c.Log.Error("menu cleanup sweep failed", "error", err)
	}
}

func (c *MenuCleanup) close(ctx context.Context, m chat.MenuMessage) error {
	if c.Clock.Now().Sub(m.CreatedAt) < 48*time.Hour {
		_, err := c.Client.Call(ctx, "deleteMessage", map[string]any{"chat_id": m.ChatID.Value, "message_id": m.MessageID})
		if err == nil {
			return c.Store.ForgetMenu(ctx, m)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			return err
		}
		if apiErr.isDescriptionContains("message to delete not found") || apiErr.IsBotRemovedFromChat() {
			return c.Store.ForgetMenu(ctx, m)
		}
		if !apiErr.isDescriptionContains("message can't be deleted") {
			return err
		}
	}

	return c.expire(ctx, m)
}

func (c *MenuCleanup) expire(ctx context.Context, m chat.MenuMessage) error {
	_, err := c.Client.Call(ctx, "editMessageText", map[string]any{
		"chat_id": m.ChatID.Value, "message_id": m.MessageID, "text": c.Texts.Get("menu.expired", m.Locale),
		"reply_markup": InlineKeyboard{InlineKeyboard: [][]InlineButton{}},
	})
	if !menuClosed(err) {
		var api *APIError
		if !errors.As(err, &api) || api.ErrorCode != http.StatusBadRequest {
			return err
		}
		// A photo or animation has no editable text. Keep the card and retire its buttons.
		if _, err = editMessageButtons(ctx, c.Client, m.ChatID.Value, m.MessageID, [][]InlineButton{}); !menuClosed(err) {
			return err
		}
	}
	return c.Store.ForgetMenu(ctx, m)
}

func menuClosed(err error) bool {
	var api *APIError
	return err == nil || errors.As(err, &api) && (api.IsNotModified() || api.IsEditUnavailable() || api.IsBotRemovedFromChat())
}
