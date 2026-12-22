package telegram

import (
	"context"
	"strconv"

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

func (h *UpdateHandler) eventTableLabel(mode chat.EventTableMode, locale common.LocaleCode) string {
	switch mode {
	case chat.EventTableFull:
		return h.Texts.Get("settings.event_table_1", locale)
	case chat.EventTableTopFive:
		return h.Texts.Get("settings.event_table_2", locale)
	case chat.EventTableCompact:
		return h.Texts.Get("settings.event_table_3", locale)
	default:
		return h.Texts.Get("settings.event_table_0", locale)
	}
}

func (h *UpdateHandler) eventTableView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	var rows [][]InlineButton
	for mode := chat.EventTableDefault; mode <= chat.EventTableCompact; mode++ {
		label := h.eventTableLabel(mode, settings.Locale)
		if mode == settings.EventTableMode {
			label = "✅ " + label
		}
		rows = append(rows, []InlineButton{button(label, "settings:event_table:"+strconv.Itoa(int(mode)))})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "settings:section:messages")})
	return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("settings.event_table_help", settings.Locale)), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) setEventTable(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, raw string) (bool, error) {
	value, err := strconv.ParseInt(raw, 10, 16)
	mode := chat.EventTableMode(value)
	if err != nil || !mode.Valid() {
		return false, newValidationError("invalid event table mode")
	}
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		changed := next.EventTableMode != mode
		next.EventTableMode = mode
		return changed
	})
	if err != nil {
		return false, err
	}
	if settings.EventTableMode != mode {
		h.logAdminAction(ctx, settings.ChatID, &cb.From, "event_table", h.eventTableLabel(mode, settings.Locale))
	}
	if err := h.toast(ctx, cb.ID, h.Texts.Get("settings.result_saved", settings.Locale)); err != nil {
		return false, err
	}
	return true, h.eventTableView(ctx, target, saved)
}
