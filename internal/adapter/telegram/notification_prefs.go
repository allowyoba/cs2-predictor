package telegram

import (
	"context"
	"fmt"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

// Every notification screen in the bot is this file. Three audiences —
// a chat's managers, a person in their own DM, an operator of the bot
// itself — but one rule: nothing is on until somebody turns it on here,
// and everything turned on here is reversible in one tap from the same
// screen. A person who regrets a switch must not have to go looking for
// where they flipped it.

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

// switchRow renders one switch as a button that toggles it. The on/off
// state is a leading ✅/❌ mark — the same convention personal_bets.go and
// screens_events.go already use for a result mark — rather than a trailing
// word, since a long label plus an appended "enabled"/"disabled" routinely
// ran past Telegram's per-button width and left the actual state cut off.
func (h *UpdateHandler) switchRow(locale common.LocaleCode, labelKey, callback string, on bool) []InlineButton {
	mark := "❌"
	if on {
		mark = "✅"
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
		rows = append(rows, []InlineButton{button(h.Texts.Get(preferenceTitleKey(category), locale), "noop")})
		for _, kind := range common.PersonalNotificationKinds {
			if common.PreferenceCategory(common.ScopeUser, string(kind)) == category {
				rows = append(rows, h.switchRow(locale, personalLabelKey(kind), "notify:toggle:"+string(kind), prefs[string(kind)]))
			}
		}
	}
	if teams, ok := h.Chats.(subscription.FavoriteRepository); ok {
		mode, err := teams.ReminderMode(ctx, userID)
		if err != nil {
			return err
		}
		key := "favorites." + string(mode)
		rows = append(rows, []InlineButton{button(h.Texts.Get("favorites.title", locale)+" · "+h.Texts.Get(key, locale), "team:home")})
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "pstats:settings")})

	text := bold(h.Texts.Get("notify.title", locale)) + "\n\n" + h.Texts.Get("notify.explainer", locale)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) toggleNotification(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, raw string) error {
	kind := common.NotificationKind(raw)
	if !common.KnownNotificationKind(kind) {
		return newValidationError("unknown notification kind %q", raw)
	}
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	on, err := repo.NotifyEnabled(ctx, common.ScopeUser, userID.Value, raw)
	if err != nil {
		return err
	}
	if err := repo.SetNotifyEnabled(ctx, common.ScopeUser, userID.Value, raw, !on); err != nil {
		return err
	}
	return h.notificationsMenu(ctx, target, userID, locale)
}

// --- what the bot posts into a chat -----------------------------------

var chatPreferenceLabels = map[common.ChatNotificationKind]string{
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

	rows := [][]InlineButton{{button(h.Texts.Get(presetLabel(common.NotificationPresetName(prefs)), locale), "settings:presets")}}
	for _, category := range []string{"matches", "tournaments", "standings"} {
		on, total := preferenceCount(prefs, category)
		rows = append(rows, []InlineButton{button(fmt.Sprintf("%s · %d/%d", h.Texts.Get(preferenceTitleKey(category), locale), on, total), "settings:notifycat:"+category)})
	}
	quietLabel := h.Texts.Get("notify.quiet_hours", locale)
	settings, err := h.Chats.Find(ctx, chatID)
	if err != nil {
		return err
	}
	if settings != nil {
		quietLabel = h.quietHoursLabel(*settings)
	}
	rows = append(rows, []InlineButton{button(quietLabel, "settings:quiet")})
	rows = append(rows, []InlineButton{h.backButton(locale, "settings:section:messages")})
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
	mediaRows, err := h.pollMediaRows(ctx, id, locale, category)
	if err != nil {
		return err
	}
	rows = append(rows, mediaRows...)
	for _, kind := range common.ChatNotificationKinds {
		if kind == common.ChatPollMedia && len(mediaRows) > 0 {
			continue
		}
		if common.PreferenceCategory(common.ScopeChat, string(kind)) == category {
			rows = append(rows, h.switchRow(locale, chatNotifyLabelKey(kind), "settings:notify:"+string(kind), common.ChatNotificationEnabled(prefs, kind)))
		}
	}
	if len(rows) == 0 {
		return newValidationError("unknown preference category")
	}
	if category == "standings" && h.Elections != nil {
		rows = append(rows, []InlineButton{button(h.Texts.Get("election.preview", locale, h.Clock.Now().Year()), "settings:year:")})
	}
	back := "settings:notify"
	switch category {
	case "polls", "ai":
		back = "settings:section:messages"
	case "appearance", "experimental":
		back = "settings:section:appearance"
	}
	rows = append(rows, []InlineButton{h.backButton(locale, back)})
	text := bold(h.Texts.Get(preferenceTitleKey(category), locale)) + "\n\n" + h.Texts.Get(preferenceHintKey(category), locale)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) toggleChatNotification(ctx context.Context, target replyTarget, chatID common.ChatID, locale common.LocaleCode, raw string) error {
	kind := common.ChatNotificationKind(raw)
	if !common.KnownChatNotification(kind) {
		return newValidationError("unknown chat notification kind %q", raw)
	}
	if err := h.flipChatNotification(ctx, chatID, kind); err != nil {
		return err
	}
	return h.chatPreferenceCategoryMenu(ctx, target, chatID, locale, common.PreferenceCategory(common.ScopeChat, raw))
}

func (h *UpdateHandler) flipChatNotification(ctx context.Context, chatID common.ChatID, kind common.ChatNotificationKind) error {
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	return chat.WithSettingsTransaction(ctx, h.Chats, chatID, func(txCtx context.Context) error {
		prefs, err := repo.NotifySettings(txCtx, common.ScopeChat, chatID.Value)
		if err != nil {
			return err
		}
		on := common.ChatNotificationEnabled(prefs, kind)
		return repo.SetNotifyEnabled(txCtx, common.ScopeChat, chatID.Value, string(kind), !on)
	})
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
		rows = append(rows, []InlineButton{button(h.Texts.Get(preferenceTitleKey(category), locale), "noop")})
		for _, kind := range common.AdminAlertKinds {
			if common.PreferenceCategory(common.ScopeOperator, string(kind)) == category {
				rows = append(rows, h.switchRow(locale, alertLabelKey(kind), "alerts:toggle:"+string(kind), common.OperatorAlertEnabled(prefs, kind)))
			}
		}
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "hub:system")})

	text := bold(h.Texts.Get("notify.alert.title", locale)) + "\n\n" + h.Texts.Get("notify.alert.explainer", locale)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) toggleAlert(ctx context.Context, target replyTarget, chatID common.ChatID, locale common.LocaleCode, raw string) error {
	kind := common.AdminAlertKind(raw)
	if !common.KnownAdminAlert(kind) {
		return newValidationError("unknown alert kind %q", raw)
	}
	repo, err := h.switchboard()
	if err != nil {
		return err
	}
	prefs, err := repo.NotifySettings(ctx, common.ScopeOperator, chatID.Value)
	on := common.OperatorAlertEnabled(prefs, kind)
	if err != nil {
		return err
	}
	if err := repo.SetNotifyEnabled(ctx, common.ScopeOperator, chatID.Value, raw, !on); err != nil {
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

func (h *UpdateHandler) pollMediaRows(ctx context.Context, id common.ChatID, locale common.LocaleCode, category string) ([][]InlineButton, error) {
	rows := [][]InlineButton{}
	if category == "polls" {
		if modes, ok := h.Chats.(interface {
			PollMediaMode(context.Context, common.ChatID) (string, error)
		}); ok {
			mode, err := modes.PollMediaMode(ctx, id)
			if err != nil {
				return nil, err
			}
			for _, value := range []string{"NONE", "PHOTO", "ANIMATION"} {
				label := h.Texts.Get(pollMediaLabel(value), locale)
				if value == mode {
					label = "✅ " + label
				}
				rows = append(rows, []InlineButton{button(label, "settings:pollmedia:"+value)})
			}
		}
	}
	return rows, nil
}
