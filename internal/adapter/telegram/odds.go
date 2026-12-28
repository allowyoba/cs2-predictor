package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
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

var previewSwitches = []struct {
	kind     common.ChatNotificationKind
	callback string
}{
	{common.ChatModelOdds, "settings:odds:model"},
	{common.ChatMarketOdds, "settings:odds:market"},
	{common.ChatMarketLate, "settings:odds:market_late"},
}

func previewKind(data string) common.ChatNotificationKind {
	for _, entry := range previewSwitches {
		if entry.callback == data {
			return entry.kind
		}
	}
	return ""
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
	rows := [][]InlineButton{h.switchRow(settings.Locale, "odds.toggle", "settings:odds:toggle", enabled)}
	if prefs, ok := h.Chats.(common.NotifySwitchboard); ok {
		values, err := prefs.NotifySettings(ctx, common.ScopeChat, settings.ChatID.Value)
		if err != nil {
			return err
		}
		rows = append(rows, h.previewRows(settings, values)...)
		text += "\n\n" + h.Texts.Get("odds.preview_help", settings.Locale)
	}
	if store, ok := h.Odds.(prediction.OddsPolicyStore); ok {
		rows = append([][]InlineButton{{button(h.Texts.Get("odds.presets", settings.Locale), "settings:odds:policy:preview:menu")}}, rows...)
		policy, err := store.OddsPolicy(ctx, settings.ChatID)
		if err != nil {
			return err
		}
		text += "\n\n" + h.Texts.Get("odds.policy.help", settings.Locale) + "\n\n" + h.Texts.Get(oddsModeLabel(policy.Mode), settings.Locale)
		for _, mode := range []prediction.OddsMode{prediction.OddsInstant, prediction.OddsWait, prediction.OddsInfo, prediction.OddsLate, prediction.OddsSeparate} {
			rows = append(rows, []InlineButton{button(statsFilterLabel(policy.Mode == mode, h.Texts.Get(oddsModeLabel(mode), settings.Locale)), "settings:odds:policy:mode:"+string(mode))})
		}
		for _, choice := range []string{"BOTH", "STANDARD", "ODDS"} {
			selected := policy.Rankings == "BOTH" && choice == "BOTH" || policy.Rankings == "SINGLE" && policy.Primary == choice
			rows = append(rows, []InlineButton{button(statsFilterLabel(selected, h.Texts.Get(oddsRankingLabel(choice), settings.Locale)), "settings:odds:policy:ranking:"+choice)})
		}
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "settings:section:polls")})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}
func (h *UpdateHandler) toggleOdds(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings) (bool, error) {
	if h.Odds == nil {
		return false, nil
	}
	var enabled bool
	if err := chat.WithSettingsTransaction(ctx, h.Chats, settings.ChatID, func(txCtx context.Context) error {
		current, err := h.Odds.OddsEnabled(txCtx, settings.ChatID)
		if err != nil {
			return err
		}
		enabled = !current
		return h.Odds.SetOddsEnabled(txCtx, settings.ChatID, enabled)
	}); err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "odds", ternary(enabled, "on", "off"))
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
	parts := strings.Split(strings.TrimPrefix(data, "settings:odds:policy:"), ":")
	if len(parts) != 2 {
		return false, newValidationError("invalid odds setting")
	}
	if parts[0] == "preview" {
		return false, h.previewOddsPreset(ctx, target, settings, parts[1])
	}
	if err := chat.WithSettingsTransaction(ctx, h.Chats, settings.ChatID, func(txCtx context.Context) error {
		if parts[0] == "preset" {
			policy, points, err := prediction.OddsPreset(parts[1])
			if err != nil {
				return newValidationError("invalid odds preset")
			}
			if points != nil {
				current, err := h.Chats.Find(txCtx, settings.ChatID)
				if err != nil {
					return err
				}
				if current == nil || !current.Active {
					return newValidationError("inactive chat")
				}
				current.PointsMode = *points
				settings, err = h.Chats.Save(txCtx, *current)
				if err != nil {
					return err
				}
			}
			return store.SetOddsPolicy(txCtx, settings.ChatID, policy)
		}
		policy, err := store.OddsPolicy(txCtx, settings.ChatID)
		if err != nil {
			return err
		}
		if err := applyOddsPolicyChoice(&policy, parts[0], parts[1]); err != nil {
			return err
		}
		return store.SetOddsPolicy(txCtx, settings.ChatID, policy)
	}); err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "odds_policy", parts[0]+":"+parts[1])
	return false, h.oddsSettings(ctx, target, settings)
}

func applyOddsPolicyChoice(policy *prediction.OddsPolicy, field, value string) error {
	switch field {
	case "mode":
		policy.Mode = prediction.OddsMode(value)
	case "ranking":
		if value == "BOTH" {
			policy.Rankings = "BOTH"
		} else {
			policy.Rankings = "SINGLE"
			policy.Primary = value
		}
	default:
		return newValidationError("invalid odds setting")
	}
	if err := policy.Validate(); err != nil {
		return newValidationError("invalid odds setting")
	}
	return nil
}

func oddsModeLabel(mode prediction.OddsMode) string {
	return map[prediction.OddsMode]string{prediction.OddsInstant: "odds.mode.INSTANT", prediction.OddsInfo: "odds.mode.INFO", prediction.OddsWait: "odds.mode.WAIT", prediction.OddsLate: "odds.mode.LATE", prediction.OddsSeparate: "odds.mode.SEPARATE"}[mode]
}
func oddsRankingLabel(value string) string {
	return map[string]string{"BOTH": "odds.rankings.BOTH", "STANDARD": "odds.rankings.STANDARD", "ODDS": "odds.rankings.ODDS"}[value]
}

func (h *UpdateHandler) previewRows(settings chat.Settings, values map[string]bool) [][]InlineButton {
	var rows [][]InlineButton
	for _, entry := range previewSwitches {
		if entry.kind == common.ChatModelOdds && !settings.GameEnabled(competition.GameCS2) && !settings.GameEnabled(competition.GameDota2) {
			continue
		}
		if entry.kind == common.ChatMarketLate && !values[string(common.ChatMarketOdds)] {
			continue
		}
		rows = append(rows, h.switchRow(settings.Locale, chatNotifyLabelKey(entry.kind), entry.callback, values[string(entry.kind)]))
	}
	return rows
}

func (h *UpdateHandler) previewOddsPreset(ctx context.Context, target replyTarget, settings chat.Settings, name string) error {
	locale := settings.Locale
	labels := map[string]struct{ title, example string }{
		"points":  {"odds.preset.points", "odds.example.points"},
		"info":    {"odds.preset.info", "odds.example.info"},
		"dual":    {"odds.preset.dual", "odds.example.dual"},
		"contest": {"odds.preset.contest", "odds.example.contest"},
	}
	text := h.Texts.Get("odds.presets", locale)
	var rows [][]InlineButton
	back := "settings:odds"
	if name == "menu" {
		for _, key := range []string{"points", "info", "dual", "contest"} {
			rows = append(rows, []InlineButton{button(h.Texts.Get(labels[key].title, locale), "settings:odds:policy:preview:"+key)})
		}
	} else {
		if _, _, err := prediction.OddsPreset(name); err != nil {
			return newValidationError("invalid odds preset")
		}
		text = h.Texts.Get(labels[name].title, locale) + "\n\n" + h.Texts.Get(labels[name].example, locale) + "\n\n" + h.Texts.Get("odds.effective", locale)
		rows = append(rows, []InlineButton{button(h.Texts.Get("odds.apply", locale), "settings:odds:policy:preset:"+name)})
		back = "settings:odds:policy:preview:menu"
	}
	rows = append(rows, []InlineButton{h.backButton(locale, back)})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}
