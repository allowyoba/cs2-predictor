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
	{common.ChatModelOdds, "cfg:odds:model"},
	{common.ChatMarketOdds, "cfg:odds:market"},
	{common.ChatMarketLate, "cfg:odds:market_late"},
}

func isPreviewPreference(kind common.ChatNotificationKind) bool {
	for _, entry := range previewSwitches {
		if entry.kind == kind {
			return true
		}
	}
	return false
}

func previewKind(data string) common.ChatNotificationKind {
	for _, entry := range previewSwitches {
		if data == entry.callback+":on" || data == entry.callback+":off" {
			return entry.kind
		}
	}
	return ""
}

func (h *UpdateHandler) oddsSettings(ctx context.Context, target replyTarget, settings chat.Settings) error {
	if h.Odds == nil {
		return nil
	}
	l := settings.Locale
	policy, err := h.oddsRankingPolicy(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	_, advanced := h.Odds.(prediction.OddsPolicyStore)
	if !advanced {
		policy.Enabled, err = h.Odds.OddsEnabled(ctx, settings.ChatID)
		if err != nil {
			return err
		}
	}
	state := h.Texts.Get(ternary(policy.Enabled, "odds.on", "odds.off"), l)
	text := h.Texts.Get("odds.settings", l, state)
	rows := [][]InlineButton{h.switchRow(l, "odds.toggle", "cfg:odds:enable:"+ternary(policy.Enabled, "off", "on"), policy.Enabled)}
	if advanced {
		rows = append(rows, []InlineButton{button(h.Texts.Get("odds.presets", l), "cfg:odds:policy:preview:menu")},
			[]InlineButton{button(h.Texts.Get("odds.publication", l, h.Texts.Get(oddsModeLabel(policy.Mode), l)), "cfg:odds:pick:mode")},
			[]InlineButton{button(h.Texts.Get("odds.display", l, h.Texts.Get(oddsRankingLabel(rankingChoice(policy)), l)), "cfg:odds:pick:ranking")})
	}
	if _, ok := h.Chats.(common.NotifySwitchboard); ok {
		rows = append(rows, []InlineButton{button(h.Texts.Get("odds.sources", l), "cfg:odds:pick:sources")})
	}
	rows = append(rows, []InlineButton{h.backButton(l, "cfg:section:polls")})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func rankingChoice(policy prediction.OddsPolicy) string {
	if policy.Rankings == "BOTH" {
		return "BOTH"
	}
	return policy.Primary
}

func (h *UpdateHandler) oddsPicker(ctx context.Context, target replyTarget, s chat.Settings, field string) error {
	l := s.Locale
	var rows [][]InlineButton
	var text string
	if field == "sources" {
		repo, err := h.switchboard()
		if err != nil {
			return err
		}
		prefs, err := repo.NotifySettings(ctx, common.ScopeChat, s.ChatID.Value)
		if err != nil {
			return err
		}
		rows = h.previewRows(s, prefs)
		text = h.Texts.Get("odds.preview_help", l)
	} else {
		policy, err := h.oddsRankingPolicy(ctx, s.ChatID)
		if err != nil {
			return err
		}
		text = h.Texts.Get("odds.policy.help", l)
		switch field {
		case "mode":
			for _, mode := range []prediction.OddsMode{prediction.OddsInstant, prediction.OddsWait, prediction.OddsInfo, prediction.OddsLate, prediction.OddsSeparate} {
				rows = append(rows, []InlineButton{button(statsFilterLabel(policy.Mode == mode, h.Texts.Get(oddsModeLabel(mode), l)), "cfg:odds:review:mode:"+string(mode))})
			}
		case "ranking":
			text = h.Texts.Get("odds.display_help", l)
			for _, choice := range []string{"BOTH", "STANDARD", "ODDS"} {
				rows = append(rows, []InlineButton{button(statsFilterLabel(rankingChoice(policy) == choice, h.Texts.Get(oddsRankingLabel(choice), l)), "cfg:odds:review:ranking:"+choice)})
			}
		default:
			return newValidationError("invalid odds page")
		}
	}
	rows = append(rows, []InlineButton{h.backButton(l, "cfg:odds")})
	return h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) reviewOddsChoice(ctx context.Context, target replyTarget, s chat.Settings, data string) error {
	field, value, ok := strings.Cut(strings.TrimPrefix(data, "cfg:odds:review:"), ":")
	policy := prediction.DefaultOddsPolicy()
	if !ok || applyOddsPolicyChoice(&policy, field, value) != nil {
		return newValidationError("invalid odds selection")
	}
	l := s.Locale
	title, details := oddsRankingLabel(value), h.Texts.Get("odds.display_help", l)
	if field == "mode" {
		title = oddsModeLabel(policy.Mode)
		disclosure := "odds.disclosure." + value
		details = h.Texts.Get(disclosure, l) + "\n" + h.Texts.Get("odds.effective", l)
	}
	rows := [][]InlineButton{{button(h.Texts.Get("odds.apply", l), "cfg:odds:policy:"+field+":"+value)}, {h.backButton(l, "cfg:odds:pick:"+field)}}
	text := bold(h.Texts.Get(title, l)) + "\n" + details
	return h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) setOddsEnabled(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, enabled bool) (bool, error) {
	if h.Odds == nil {
		return false, newValidationError("odds unavailable")
	}
	if err := chat.WithSettingsTransaction(ctx, h.Chats, s.ChatID, func(tx context.Context) error { return h.Odds.SetOddsEnabled(tx, s.ChatID, enabled) }); err != nil {
		return false, err
	}
	h.logAdminAction(ctx, s.ChatID, &cb.From, "odds", ternary(enabled, "on", "off"))
	return false, h.oddsSettings(ctx, target, s)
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
	return h.renderOddsPeriod(ctx, target, settings, scoring.ForEvent(common.EventID{Value: id}), page, "g:stats")
}

func (h *UpdateHandler) changeOddsPolicy(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	store, ok := h.Odds.(prediction.OddsPolicyStore)
	if !ok {
		return false, nil
	}
	parts := strings.Split(strings.TrimPrefix(data, "cfg:odds:policy:"), ":")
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
		rows = append(rows, h.switchRow(settings.Locale, chatNotifyLabelKey(entry.kind), entry.callback+ternary(values[string(entry.kind)], ":off", ":on"), values[string(entry.kind)]))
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
	back := "cfg:odds"
	if name == "menu" {
		for _, key := range []string{"points", "info", "dual", "contest"} {
			rows = append(rows, []InlineButton{button(h.Texts.Get(labels[key].title, locale), "cfg:odds:policy:preview:"+key)})
		}
	} else {
		if _, _, err := prediction.OddsPreset(name); err != nil {
			return newValidationError("invalid odds preset")
		}
		text = h.Texts.Get(labels[name].title, locale) + "\n\n" + h.Texts.Get(labels[name].example, locale) + "\n\n" + h.Texts.Get("odds.effective", locale)
		rows = append(rows, []InlineButton{button(h.Texts.Get("odds.apply", locale), "cfg:odds:policy:preset:"+name)})
		back = "cfg:odds:policy:preview:menu"
	}
	rows = append(rows, []InlineButton{h.backButton(locale, back)})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}
