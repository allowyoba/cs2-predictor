package telegram

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"cybersport-predictor/internal/platform/common"
)

type menuState interface {
	WithMenuState(context.Context, int64, func(context.Context, map[string]string) error) error
	RecordMenu(context.Context, int64, string, string, time.Time) error
}

func (c *Client) SyncMenu(ctx context.Context, store menuState, url string, timeout time.Duration, log *slog.Logger) {
	for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
		task, cancel := context.WithTimeout(ctx, timeout)
		err := c.syncMenuOnce(task, store, url)
		cancel()
		if err == nil || ctx.Err() != nil {
			return
		}
		log.Warn("telegram menu sync failed", "reason", common.OperationalFailure(err))
		if attempt == 2 {
			return
		}
		delay := time.Minute << attempt
		if deferred, ok := errors.AsType[*common.DeferredError](err); ok {
			delay = max(delay, time.Until(deferred.Until))
		}
		if c.sleep(ctx, delay) != nil {
			return
		}
	}
}

func (c *Client) syncMenuOnce(ctx context.Context, store menuState, url string) error {
	bot := c.botID()
	if bot <= 0 {
		return errors.New("missing menu bot identity")
	}
	return store.WithMenuState(ctx, bot, func(ctx context.Context, known map[string]string) error {
		writes := append([]menuWrite{{"button", "setChatMenuButton", menuButtonPayload(url)}}, commandWrites()...)
		var rejected error
		for _, w := range writes {
			if err := c.applyMenuWrite(ctx, store, bot, w, known[w.slot]); err != nil {
				if api, ok := errors.AsType[*APIError](err); ok && api.ErrorCode == 400 {
					rejected = err
					continue
				}
				return err
			}
		}
		return rejected
	})
}

func (c *Client) applyMenuWrite(ctx context.Context, store menuState, bot int64, w menuWrite, previous string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := json.Marshal([]any{w.method, w.body})
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if previous == digest {
		return nil
	}
	// Invalidate before changing Telegram so rollback cannot trust an old receipt.
	if previous != "" {
		if err := store.RecordMenu(ctx, bot, w.slot, "", time.Time{}); err != nil {
			return err
		}
	}
	result, err := c.doCall(ctx, w.method, w.body)
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if api, ok := errors.AsType[*APIError](err); ok && api.IsRateLimited() {
		until := time.Now().Add(api.retryAfterDuration())
		return errors.Join(common.Deferred(until, "menu cooldown"), store.RecordMenu(save, bot, "cooldown", "", until))
	}
	if err != nil {
		return err
	}
	if string(result) != "true" {
		return errors.New("unconfirmed menu change")
	}
	return store.RecordMenu(save, bot, w.slot, digest, time.Now().Add(24*time.Hour))
}
