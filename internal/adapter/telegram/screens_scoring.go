package telegram

import (
	"context"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func (h *UpdateHandler) pointsModeLabel(mode competition.PointsMode, locale common.LocaleCode) string {
	switch mode {
	case competition.PointsSeries:
		return h.Texts.Get("settings.scoring_series", locale)
	case competition.PointsDistance:
		return h.Texts.Get("settings.scoring_distance", locale)
	case competition.PointsExact:
		return h.Texts.Get("settings.scoring_exact", locale)
	default:
		return h.Texts.Get("settings.scoring_current", locale)
	}
}

func (h *UpdateHandler) pointsModeView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	current := settings.PointsMode
	if current == "" {
		current = competition.PointsCurrent
	}
	locale := settings.Locale
	var rows [][]InlineButton
	for _, mode := range scoringModes {
		label := statsFilterLabel(current == mode, h.pointsModeLabel(mode, locale))
		rows = append(rows, []InlineButton{button(label, "cfg:scoring:"+string(mode))})
	}
	if target.chatID.Value > 0 && settings.ChatID.Value < 0 {
		extra, err := h.overrideRows(ctx, settings)
		if err != nil {
			return err
		}
		rows = append(rows, extra...)
	}
	rows = append(rows, []InlineButton{h.ruleButton("exact_tiebreak", settings.ExactTiebreak, locale)},
		[]InlineButton{h.backButton(locale, "cfg:section:polls")})
	return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("settings.scoring_help", locale)), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) setPointsMode(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, mode competition.PointsMode) (bool, error) {
	if !mode.Valid() {
		return false, newValidationError("invalid points mode")
	}
	var changed bool
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		changed = next.PointsMode != mode
		next.PointsMode = mode
		return changed
	})
	if err != nil {
		return false, err
	}
	if changed {
		h.logAdminAction(ctx, saved.ChatID, &cb.From, "scoring", h.pointsModeLabel(mode, saved.Locale))
	}
	return false, h.pointsModeView(ctx, target, saved)
}
