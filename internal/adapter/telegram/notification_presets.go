package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
	"strings"
)

func (h *UpdateHandler) notificationPresets(ctx context.Context, target replyTarget, settings chat.Settings, name string, apply bool) error {
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	if name == "" {
		rows := [][]InlineButton{}
		for _, key := range []string{"minimal", "basic", "all"} {
			rows = append(rows, []InlineButton{button(h.Texts.Get(presetLabel(key), settings.Locale), "settings:preset:"+key)})
		}
		rows = append(rows, []InlineButton{h.backButton(settings.Locale, "settings:notify")})
		return h.respond(ctx, target, h.Texts.Get("notify.preset.choose", settings.Locale), &InlineKeyboard{InlineKeyboard: rows})
	}
	desired := common.NotificationPreset(name)
	if desired == nil {
		return newValidationError("invalid preset")
	}
	if apply {
		if err := h.applyNotificationPreset(ctx, repo, settings.ChatID, desired); err != nil {
			return err
		}
		return h.chatNotificationsMenu(ctx, target, settings.ChatID, settings.Locale)
	}

	prefs, err := repo.NotifySettings(ctx, common.ScopeChat, settings.ChatID.Value)
	if err != nil {
		return err
	}
	lines := []string{h.Texts.Get("notify.preset.preview", settings.Locale, h.Texts.Get(presetLabel(name), settings.Locale))}
	for _, kind := range common.ChatNotificationKinds {
		on, exists := desired[string(kind)]
		if !exists || common.ChatNotificationEnabled(prefs, kind) == on {
			continue
		}
		mark := "❌ "
		if on {
			mark = "✅ "
		}
		lines = append(lines, mark+h.Texts.Get(chatNotifyLabelKey(kind), settings.Locale))
	}
	if len(lines) == 1 {
		lines = append(lines, h.Texts.Get("notify.preset.unchanged", settings.Locale))
	}
	lines = append(lines, "", h.Texts.Get("notify.preset.messages", settings.Locale))
	for _, kind := range common.ChatNotificationKinds {
		if desired[string(kind)] {
			lines = append(lines, "• "+h.Texts.Get(chatNotifyLabelKey(kind), settings.Locale))
		}
	}
	lines = append(lines, "", h.quietHoursLabel(settings), h.Texts.Get("notify.quiet_scope_hint", settings.Locale))
	return h.respond(ctx, target, strings.Join(lines, "\n"), &InlineKeyboard{InlineKeyboard: [][]InlineButton{{button(h.Texts.Get("notify.preset.apply", settings.Locale), "settings:presetapply:"+name)}, {h.backButton(settings.Locale, "settings:presets")}}})
}

func presetLabel(name string) string {
	switch name {
	case "minimal":
		return "notify.preset.minimal"
	case "basic":
		return "notify.preset.basic"
	case "all":
		return "notify.preset.all"
	default:
		return "notify.preset.custom"
	}
}

func (h *UpdateHandler) applyNotificationPreset(ctx context.Context, repo common.NotifySwitchboard, id common.ChatID, desired map[string]bool) error {
	write := func(ctx context.Context) error {
		for _, kind := range common.ChatNotificationKinds {
			on, exists := desired[string(kind)]
			if !exists {
				continue
			}
			if err := repo.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(kind), on); err != nil {
				return err
			}
		}
		return nil
	}
	if h.RunTx != nil {
		return h.RunTx(ctx, write)
	}
	return write(ctx)
}
