package telegram

import (
	"context"
	"fmt"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// switchboard resolves the preference store. Like the other personal ports
// it is an assertion, since the same postgres repository implements every
// chat port; a deployment wired without it gets an error screen rather
// than a panic.
func switchboardOf(chats any) (common.NotifySwitchboard, error) {
	repo, ok := chats.(common.NotifySwitchboard)
	if !ok {
		return nil, fmt.Errorf("chat repository does not support notification preferences")
	}
	return repo, nil
}

func (h *UpdateHandler) switchboard() (common.NotifySwitchboard, error) {
	return switchboardOf(h.Chats)
}

func (h *UpdateHandler) switchRow(locale common.LocaleCode, labelKey, callback string, on bool) []InlineButton {
	mark := "○"
	if on {
		mark = "✓"
	}
	return []InlineButton{button(mark+" "+h.Texts.Get(labelKey, locale), callback)}
}

// --- a person's own DM ------------------------------------------------

// personalLabelKey names one personal notification for the screen.
func personalLabelKey(kind common.NotificationKind) string {
	switch kind {
	case common.NotifyResultRecaps:
		return "notify.recaps"
	case common.NotifyEventRecaps:
		return "notify.event_recaps"
	default:
		return "notify.reminders"
	}
}

func (h *UpdateHandler) notificationsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	prefs, err := repo.NotifySettings(ctx, common.ScopeUser, userID.Value)
	if err != nil {
		return err
	}

	rows := make([][]InlineButton, 0, len(common.PersonalNotificationKinds)+1)
	for _, category := range common.PersonalPreferenceCategories {
		for _, kind := range common.PersonalNotificationKinds {
			if common.PreferenceCategory(common.ScopeUser, string(kind)) == category {
				on := prefs[string(kind)]
				rows = append(rows, h.switchRow(locale, personalLabelKey(kind), preferenceAction("prefs:set:", string(kind), on), on))
			}
		}
	}
	if teams, ok := h.Chats.(subscription.FavoriteRepository); ok {
		mode, err := teams.ReminderMode(ctx, userID)
		if err != nil {
			return err
		}
		key := "favorites." + string(mode)
		rows = append(rows, []InlineButton{button(h.Texts.Get("favorites.title", locale)+" · "+h.Texts.Get(key, locale), favoriteListRoute("n", common.ChatID{Value: callbackScopeFrom(ctx).origin}, 0))})
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "d:settings")})

	text := bold(h.Texts.Get("notify.title", locale)) + "\n\n" + h.Texts.Get("notify.explainer", locale)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func preferenceAction(prefix, kind string, current bool) string {
	return prefix + ternary(current, "off:", "on:") + kind
}

func parsePreference(data string) (string, bool, error) {
	state, kind, ok := strings.Cut(data, ":")
	if !ok || (state != "on" && state != "off") || kind == "" {
		return "", false, newValidationError("invalid preference")
	}
	return kind, state == "on", nil
}

func (h *UpdateHandler) setNotification(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, raw string) error {
	raw, on, err := parsePreference(raw)
	if err != nil {
		return err
	}
	kind := common.NotificationKind(raw)
	if !common.KnownNotificationKind(kind) {
		return newValidationError("unknown notification kind %q", raw)
	}
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	if err := repo.SetNotifyEnabled(ctx, common.ScopeUser, userID.Value, raw, on); err != nil {
		return err
	}
	return h.notificationsMenu(ctx, target, userID, locale)
}

// --- what the bot posts into a chat -----------------------------------

var chatPreferenceLabels = map[common.ChatNotificationKind]string{
	common.ChatHolidayNewYear:        "notify.chat.holiday_new_year",
	common.ChatHolidayChristmas:      "notify.chat.holiday_christmas",
	common.ChatHolidayVictoryDay:     "notify.chat.holiday_victory_day",
	common.ChatNotifyNewEvents:       "notify.chat.new_events",
	common.ChatNotifyEventEve:        "notify.chat.event_eve",
	common.ChatNotifyEventFinished:   "notify.chat.event_finished",
	common.ChatPlayerYear:            "notify.chat.player_of_year",
	common.ChatNotifyDigests:         "notify.chat.digests",
	common.ChatHidePollResults:       "notify.chat.hide_poll_results",
	common.ChatModelOdds:             "notify.chat.model_odds",
	common.ChatMarketOdds:            "notify.chat.market_odds",
	common.ChatMarketLate:            "notify.chat.market_late",
	common.ChatAIParticipant:         "notify.chat.ai_participant",
	common.ChatOddsInfo:              "notify.chat.odds_info",
	common.ChatOddsMissing:           "notify.chat.odds_missing",
	common.ChatPollMedia:             "notify.chat.poll_media",
	common.ChatVisualCards:           "notify.chat.visual_cards",
	common.ChatWidgets:               "notify.chat.widgets",
	common.ChatWidgetMotion:          "notify.chat.widget_motion",
	common.ChatPinPolls:              "notify.chat.pin_polls",
	common.ChatNotifyMilestones:      "notify.chat.milestones",
	common.ChatNotifyTargetCrossSell: "notify.chat.target_cross_sell",
	common.ChatNotifyStreams:         "notify.chat.streams",
}

func chatNotifyLabelKey(kind common.ChatNotificationKind) string {
	if key, ok := chatPreferenceLabels[kind]; ok {
		return key
	}
	return "notify.chat.streams"
}

func (h *UpdateHandler) chatNotificationsMenu(ctx context.Context, target replyTarget, chatID common.ChatID, locale common.LocaleCode) error {
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	prefs, err := repo.NotifySettings(ctx, common.ScopeChat, chatID.Value)
	if err != nil {
		return err
	}

	rows := [][]InlineButton{{button(h.Texts.Get(presetLabel(common.NotificationPresetName(prefs)), locale), "cfg:presets")}}
	for _, category := range []string{"matches", "tournaments", "standings", "holidays"} {
		on, total := preferenceCount(prefs, category)
		rows = append(rows, []InlineButton{button(fmt.Sprintf("%s · %d/%d", h.Texts.Get(preferenceTitleKey(category), locale), on, total), "cfg:notifycat:"+category)})
	}
	quietLabel := h.Texts.Get("notify.quiet_hours", locale)
	settings, err := h.Chats.Find(ctx, chatID)
	if err != nil {
		return err
	}
	if settings != nil {
		quietLabel = h.quietHoursLabel(*settings)
	}
	rows = append(rows, []InlineButton{button(quietLabel, "cfg:quiet")})
	rows = append(rows, []InlineButton{h.backButton(locale, "cfg:section:messages")})
	text := bold(h.Texts.Get("notify.chat.title", locale)) + "\n\n" + h.Texts.Get("notify.chat.explainer", locale) + "\n\n" + h.Texts.Get("notify.quiet_scope_hint", locale)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}
func preferenceCount(prefs map[string]bool, category string) (on, total int) {
	for _, kind := range common.ChatNotificationKinds {
		if common.PreferenceCategory(common.ScopeChat, string(kind)) == category {
			total++
			if common.ChatNotificationEnabled(prefs, kind) {
				on++
			}
		}
	}
	return on, total
}
func (h *UpdateHandler) chatPreferenceCategoryMenu(ctx context.Context, target replyTarget, id common.ChatID, locale common.LocaleCode, category string) error {
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	prefs, err := repo.NotifySettings(ctx, common.ScopeChat, id.Value)
	if err != nil {
		return err
	}
	rows := [][]InlineButton{}
	mediaRows, err := h.pollMediaRows(ctx, id, locale, category, prefs)
	if err != nil {
		return err
	}
	rows = append(rows, mediaRows...)
	for _, kind := range common.ChatNotificationKinds {
		if h.Odds != nil && isPreviewPreference(kind) {
			continue
		}
		if kind == common.ChatPollMedia && len(mediaRows) > 0 {
			continue
		}
		if common.PreferenceCategory(common.ScopeChat, string(kind)) == category {
			on := common.ChatNotificationEnabled(prefs, kind)
			rows = append(rows, h.switchRow(locale, chatNotifyLabelKey(kind), preferenceAction("cfg:pref:", string(kind), on), on))
		}
	}
	if len(rows) == 0 {
		return newValidationError("unknown preference category")
	}
	if category == "standings" && h.Elections != nil {
		rows = append(rows, []InlineButton{button(h.Texts.Get("election.open", locale), "cfg:year:")})
	}
	back := "cfg:notify"
	switch category {
	case "polls", "ai":
		back = "cfg:section:polls"
	case "appearance", "experimental":
		back = "cfg:section:appearance"
	}
	rows = append(rows, []InlineButton{h.backButton(locale, back)})
	text := bold(h.Texts.Get(preferenceTitleKey(category), locale)) + "\n\n" + h.Texts.Get(preferenceHintKey(category), locale)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) setChatNotification(ctx context.Context, cb *CallbackQuery, chatID common.ChatID, kind common.ChatNotificationKind, on bool) error {
	if !common.KnownChatNotification(kind) {
		return newValidationError("unknown chat notification")
	}
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	var changed bool
	err = chat.WithSettingsTransaction(ctx, h.Chats, chatID, func(txCtx context.Context) error {
		prefs, err := repo.NotifySettings(txCtx, common.ScopeChat, chatID.Value)
		if err != nil {
			return err
		}
		changed = common.ChatNotificationEnabled(prefs, kind) != on
		if !changed {
			return nil
		}
		return repo.SetNotifyEnabled(txCtx, common.ScopeChat, chatID.Value, string(kind), on)
	})
	if err == nil && changed {
		h.logAdminAction(ctx, chatID, &cb.From, "notify", string(kind))
	}
	return err
}

// --- the bot's own operators ------------------------------------------

func alertLabelKey(kind common.AdminAlertKind) string {
	switch kind {
	case common.AdminAlertChatMembership:
		return "notify.alert.chat_membership"
	case common.AdminAlertRelease:
		return "notify.alert.release"
	case common.AdminAlertProviderDown:
		return "notify.alert.providers"
	case common.AdminAlertWebhookBroken:
		return "notify.alert.webhook"
	case common.AdminAlertDeadLetters:
		return "notify.alert.dead_letters"
	default:
		return "notify.alert.host"
	}
}

func (h *UpdateHandler) alertsMenu(ctx context.Context, target replyTarget, chatID common.ChatID, locale common.LocaleCode) error {
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	prefs, err := repo.NotifySettings(ctx, common.ScopeOperator, chatID.Value)
	if err != nil {
		return err
	}

	rows := make([][]InlineButton, 0, len(common.AdminAlertKinds)+1)
	for _, category := range common.OperatorPreferenceCategories {
		for _, kind := range common.AdminAlertKinds {
			if common.PreferenceCategory(common.ScopeOperator, string(kind)) == category {
				on := common.OperatorAlertEnabled(prefs, kind)
				rows = append(rows, h.switchRow(locale, alertLabelKey(kind), preferenceAction("ops:alert:", string(kind), on), on))
			}
		}
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "ops:home")})

	text := bold(h.Texts.Get("notify.alert.title", locale)) + "\n\n" + h.Texts.Get("notify.alert.explainer", locale)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) setAlert(ctx context.Context, target replyTarget, chatID common.ChatID, locale common.LocaleCode, raw string) error {
	raw, on, err := parsePreference(raw)
	if err != nil {
		return err
	}
	kind := common.AdminAlertKind(raw)
	if !common.KnownAdminAlert(kind) {
		return newValidationError("unknown alert kind %q", raw)
	}
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	if err := repo.SetNotifyEnabled(ctx, common.ScopeOperator, chatID.Value, raw, on); err != nil {
		return err
	}
	return h.alertsMenu(ctx, target, chatID, locale)
}

var preferenceTitles = map[string]string{
	"polls":        "notify.section.polls",
	"ai":           "notify.section.ai",
	"matches":      "notify.section.matches",
	"tournaments":  "notify.section.tournaments",
	"standings":    "notify.section.standings",
	"holidays":     "notify.section.holidays",
	"appearance":   "notify.section.appearance",
	"experimental": "notify.section.experimental",
	"operations":   "notify.section.operations",
	"delivery":     "notify.section.delivery",
	"membership":   "notify.section.membership",
	"releases":     "notify.section.releases",
}

func preferenceTitleKey(category string) string { return preferenceTitles[category] }

var preferenceHints = map[string]string{
	"polls":        "notify.hint.polls",
	"ai":           "notify.hint.ai",
	"matches":      "notify.hint.matches",
	"tournaments":  "notify.hint.tournaments",
	"standings":    "notify.hint.standings",
	"holidays":     "notify.hint.holidays",
	"appearance":   "notify.hint.appearance",
	"experimental": "notify.hint.experimental",
}

func preferenceHintKey(category string) string { return preferenceHints[category] }

func pollMediaLabel(mode string) string {
	switch mode {
	case "PHOTO":
		return "notify.media.photo"
	case "ANIMATION":
		return "notify.media.animation"
	default:
		return "notify.media.none"
	}
}
func (h *UpdateHandler) setPollMedia(ctx context.Context, target replyTarget, id common.ChatID, locale common.LocaleCode, mode string) error {
	store, ok := h.Chats.(interface {
		SetPollMediaMode(context.Context, common.ChatID, string) error
	})
	if !ok {
		return newValidationError("media settings unavailable")
	}
	if mode != "NONE" && mode != "PHOTO" && mode != "ANIMATION" {
		return newValidationError("invalid media mode")
	}
	if err := chat.WithSettingsTransaction(ctx, h.Chats, id, func(txCtx context.Context) error {
		return store.SetPollMediaMode(txCtx, id, mode)
	}); err != nil {
		return err
	}
	return h.chatPreferenceCategoryMenu(ctx, target, id, locale, "polls")
}

func (h *UpdateHandler) pollMediaRows(ctx context.Context, id common.ChatID, locale common.LocaleCode, category string, prefs map[string]bool) ([][]InlineButton, error) {
	rows := [][]InlineButton{}
	if category == "polls" {
		if _, ok := h.Chats.(interface {
			PollMediaMode(context.Context, common.ChatID) (string, error)
		}); ok {
			mode, err := common.ConfiguredPollMedia(ctx, h.Chats, id, prefs)
			if err != nil {
				return nil, err
			}
			for _, value := range []string{"NONE", "PHOTO", "ANIMATION"} {
				label := h.Texts.Get(pollMediaLabel(value), locale)
				if value == mode {
					label = "✅ " + label
				}
				rows = append(rows, []InlineButton{button(label, "cfg:pollmedia:"+value)})
			}
		}
	}
	return rows, nil
}
