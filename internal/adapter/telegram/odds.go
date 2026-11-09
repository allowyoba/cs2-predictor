package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
	"strconv"
	"strings"
)

type OddsStore interface {
	prediction.OddsSettings
	scoring.OddsLeaderboard
}

func (h *UpdateHandler) oddsSettings(ctx context.Context, target replyTarget, settings chat.Settings) error {
	if h.Odds == nil {
		return nil
	}
	enabled, err := h.Odds.OddsEnabled(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	state := h.Texts.Get("odds.off", settings.Locale)
	if enabled {
		state = h.Texts.Get("odds.on", settings.Locale)
	}
	text := h.Texts.Get("odds.settings", settings.Locale, state)
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{button(h.Texts.Get("odds.toggle", settings.Locale), "settings:odds:toggle")}, {h.backButton(settings.Locale, "menu:settings")}}}
	if store, ok := h.Odds.(prediction.OddsPolicyStore); ok {
		policy, err := store.OddsPolicy(ctx, settings.ChatID)
		if err != nil {
			return err
		}
		text += "\n\n" + h.Texts.Get("odds.policy.help", settings.Locale) + "\n\n" + h.Texts.Get(oddsModeLabel(policy.Mode), settings.Locale)
		rows := [][]InlineButton{kb.InlineKeyboard[0]}
		for _, mode := range []prediction.OddsMode{prediction.OddsWait, prediction.OddsInfo, prediction.OddsLate, prediction.OddsSeparate} {
			rows = append(rows, []InlineButton{button(statsFilterLabel(policy.Mode == mode, h.Texts.Get(oddsModeLabel(mode), settings.Locale)), "settings:odds:policy:mode:"+string(mode))})
		}
		for _, choice := range []string{"BOTH", "STANDARD", "ODDS"} {
			selected := policy.Rankings == "BOTH" && choice == "BOTH" || policy.Rankings == "SINGLE" && policy.Primary == choice
			rows = append(rows, []InlineButton{button(statsFilterLabel(selected, h.Texts.Get(oddsRankingLabel(choice), settings.Locale)), "settings:odds:policy:ranking:"+choice)})
		}
		rows = append(rows, kb.InlineKeyboard[1])
		kb.InlineKeyboard = rows
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &kb)
}
func (h *UpdateHandler) toggleOdds(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings) (bool, error) {
	if h.Odds == nil {
		return false, nil
	}
	enabled, err := h.Odds.OddsEnabled(ctx, settings.ChatID)
	if err != nil {
		return false, err
	}
	if err := h.Odds.SetOddsEnabled(ctx, settings.ChatID, !enabled); err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "odds", ternary(!enabled, "on", "off"))
	return false, h.oddsSettings(ctx, target, settings)
}
func (h *UpdateHandler) oddsBoard(ctx context.Context, target replyTarget, settings chat.Settings, data string) error {
	if h.Odds == nil {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(data, "stats:odds:"), ":")
	id, err := uuid.Parse(parts[0])
	if err != nil {
		return newValidationError("invalid event id")
	}
	page := 0
	if len(parts) > 1 {
		page, _ = strconv.Atoi(parts[1])
	}
	return h.renderOddsPeriod(ctx, target, settings, scoring.ForEvent(common.EventID{Value: id}), page)
}

func (h *UpdateHandler) changeOddsPolicy(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	store, ok := h.Odds.(prediction.OddsPolicyStore)
	if !ok {
		return false, nil
	}
	p, err := store.OddsPolicy(ctx, settings.ChatID)
	if err != nil {
		return false, err
	}
	parts := strings.Split(strings.TrimPrefix(data, "settings:odds:policy:"), ":")
	if len(parts) != 2 {
		return false, newValidationError("invalid odds setting")
	}
	switch parts[0] {
	case "mode":
		p.Mode = prediction.OddsMode(parts[1])
	case "ranking":
		if parts[1] == "BOTH" {
			p.Rankings = "BOTH"
		} else {
			p.Rankings = "SINGLE"
			p.Primary = parts[1]
		}
	default:
		return false, newValidationError("invalid odds setting")
	}
	if err := p.Validate(); err != nil {
		return false, newValidationError("invalid odds setting")
	}
	if err := store.SetOddsPolicy(ctx, settings.ChatID, p); err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "odds_policy", parts[0]+":"+parts[1])
	return false, h.oddsSettings(ctx, target, settings)
}

func oddsModeLabel(mode prediction.OddsMode) string {
	return map[prediction.OddsMode]string{prediction.OddsInfo: "odds.mode.INFO", prediction.OddsWait: "odds.mode.WAIT", prediction.OddsLate: "odds.mode.LATE", prediction.OddsSeparate: "odds.mode.SEPARATE"}[mode]
}
func oddsRankingLabel(value string) string {
	return map[string]string{"BOTH": "odds.rankings.BOTH", "STANDARD": "odds.rankings.STANDARD", "ODDS": "odds.rankings.ODDS"}[value]
}
