package telegram

import (
	"context"
	"strconv"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

func (h *UpdateHandler) resultListVisibilityLabel(mode chat.ResultListVisibility, locale common.LocaleCode) string {
	switch mode {
	case chat.ResultListsHidden:
		return h.Texts.Get("settings.result_lists_hidden", locale)
	case chat.ResultListsMajorFinalOpen:
		return h.Texts.Get("settings.result_lists_final", locale)
	default:
		return h.Texts.Get("settings.result_lists_open", locale)
	}
}

func (h *UpdateHandler) resultListVisibilityView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	locale := settings.Locale
	var rows [][]InlineButton
	for _, mode := range []chat.ResultListVisibility{chat.ResultListsOpen, chat.ResultListsHidden, chat.ResultListsMajorFinalOpen} {
		label := h.resultListVisibilityLabel(mode, locale)
		if mode == settings.ResultListVisibility {
			label = "✅ " + label
		}
		rows = append(rows, []InlineButton{button(label, "settings:result_lists:"+strconv.Itoa(int(mode)))})
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "settings:section:messages")})
	return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("settings.result_lists_help", locale)), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) setResultListVisibility(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, raw string) (bool, error) {
	value, err := strconv.ParseInt(raw, 10, 16)
	if err != nil || value < int64(chat.ResultListsOpen) || value > int64(chat.ResultListsMajorFinalOpen) {
		return false, newValidationError("invalid result list visibility")
	}
	mode := chat.ResultListVisibility(value)
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		changed := next.ResultListVisibility != mode
		next.ResultListVisibility = mode
		return changed
	})
	if err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "result_lists", h.resultListVisibilityLabel(mode, settings.Locale))
	if err := h.toast(ctx, cb.ID, h.Texts.Get("settings.result_saved", settings.Locale)); err != nil {
		return false, err
	}
	return true, h.resultListVisibilityView(ctx, target, saved)
}

func (h *UpdateHandler) reportLabel(key string, mode int, locale common.LocaleCode) string {
	return h.Texts.Get(reportKey(key)+"_"+strconv.Itoa(mode), locale)
}
func reportKey(key string) string { return "settings." + key }

func reportOptionRoute(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	key, raw, change := strings.Cut(strings.TrimPrefix(data, "settings:"), ":")
	switch key {
	case "notification_mode":
		return reportOption(h, ctx, cb, target, settings, key, raw, change, chat.NotifyMinimal, func(row *chat.Settings) *chat.NotificationMode { return &row.NotificationMode })
	case "event_table":
		return reportOption(h, ctx, cb, target, settings, key, raw, change, chat.EventTableCompact, func(row *chat.Settings) *chat.EventTableMode { return &row.EventTableMode })
	default:
		return false, newValidationError("unknown report option")
	}
}

func reportOption[T ~int16](h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, key, raw string, change bool, last T, field func(*chat.Settings) *T) (bool, error) {
	if change {
		value, err := strconv.ParseInt(raw, 10, 16)
		if err != nil || value < 0 || value > int64(last) {
			return false, newValidationError("invalid report option")
		}
		mode := T(value)
		changed := false
		settings, err = chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
			current := field(next)
			changed = *current != mode
			*current = mode
			return changed
		})
		if err != nil {
			return false, err
		}
		if changed {
			h.logAdminAction(ctx, settings.ChatID, &cb.From, key, h.reportLabel(key, int(mode), settings.Locale))
		}
		if err := h.toast(ctx, cb.ID, h.Texts.Get("settings.result_saved", settings.Locale)); err != nil {
			return false, err
		}
	}
	var rows [][]InlineButton
	for mode := T(0); mode <= last; mode++ {
		label := h.reportLabel(key, int(mode), settings.Locale)
		if mode == *field(&settings) {
			label = "✅ " + label
		}
		rows = append(rows, []InlineButton{button(label, "settings:"+key+":"+strconv.Itoa(int(mode)))})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "settings:section:messages")})
	return change, h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get(reportKey(key)+"_help", settings.Locale)), &InlineKeyboard{InlineKeyboard: rows})
}
