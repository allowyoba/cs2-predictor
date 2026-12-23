package telegram

import (
	"context"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

// helpView shows commands for the current chat type and links to the scoring rules.
// Keep group-only commands out of private-chat help and vice versa.
func (h *UpdateHandler) helpView(ctx context.Context, target replyTarget, locale common.LocaleCode, backData string, private bool) error {
	key := "help.group"
	if private {
		key = "help.private"
	}
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("menu.rules", locale), rulesTarget(backData))},
		{h.backButton(locale, backData)},
	}}
	return h.respond(ctx, target, h.Texts.Get(key, locale), kb)
}

// rulesTarget encodes where the rules screen should return to, so opening
// the rules from help doesn't drop somebody back at a menu they did not
// come from.
func rulesTarget(backData string) string {
	if backData == "" {
		return "menu:rules"
	}
	return "menu:rules:" + backData
}

func (h *UpdateHandler) rulesView(ctx context.Context, target replyTarget, settings chat.Settings, back string) error {
	locale := settings.Locale
	text := h.scoringRules(settings)
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, back)}}}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), kb)
}

func (h *UpdateHandler) scoringRules(settings chat.Settings) string {
	locale, mode := settings.Locale, settings.PointsMode
	sections := []string{h.Texts.Get("rules.text", locale)}
	if settings.ChatID.Value >= 0 {
		sections = append(sections, h.Texts.Get("rules.private", locale), h.Texts.Get("rules.series", locale),
			h.Texts.Get("rules.standard", locale), h.Texts.Get("rules.current", locale),
			h.Texts.Get("rules.distance", locale), h.Texts.Get("rules.exact", locale))
	} else {
		if !mode.Valid() {
			mode = competition.PointsCurrent
		}
		sections = append(sections, h.Texts.Get("rules.chat_scoring", locale, h.pointsModeLabel(mode, locale)))
		if mode != competition.PointsSeries {
			sections = append(sections, h.Texts.Get("rules.standard", locale))
		}
		key := "rules." + string(mode)
		sections = append(sections, h.Texts.Get(key, locale))
		if settings.ExactTiebreak {
			sections = append(sections, h.Texts.Get("rules.tiebreak", locale))
		}
	}
	return strings.Join(append(sections, h.Texts.Get("rules.closing", locale)), "\n\n")
}
