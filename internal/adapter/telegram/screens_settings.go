package telegram

import (
	"context"
	"strconv"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

// The per-chat settings screens: preferences, moderators, and the record
// of who changed what.

func topTierToastText(texts *Texts, settings chat.Settings) string {
	return texts.Get("settings.top_tier_toast", settings.Locale, tournamentMode(settings.DefaultTopTierOnly, settings.Locale))
}

// localeName spells out `of` (the language being named) in `in` (the
// language the reader is using) — e.g. RU named in EN is "Russian".
func (h *UpdateHandler) localeName(of, in common.LocaleCode) string {
	return h.Texts.Get(ternary(of == common.LocaleEN, "locale.english", "locale.russian"), in)
}

func (h *UpdateHandler) settingsView(ctx context.Context, target replyTarget, settings chat.Settings, dmContext bool) error {
	locale := settings.Locale
	category, _ := ctx.Value(settingsCategoryKey{}).(string)
	controls, err := h.visibleControls(ctx, target, settings.ChatID)
	if err != nil {
		return err
	}
	sections := h.settingsSections(settings, controls)
	text := bold(escapeHTML(h.Texts.Get("menu.settings", locale)))
	var rows [][]InlineButton
	if category == "" && controls.admin {
		rows = append(rows, []InlineButton{button(h.Texts.Get("setup.title", locale), "setup:pick:0")})
	}
	if !controls.settings && category != "access" {
		category = ""
	}
	for _, section := range sections {
		if !controls.settings && section.category != "access" {
			continue
		}
		if category == "" {
			rows = append(rows, []InlineButton{button(h.Texts.Get(section.titleKey, locale), "settings:section:"+section.category)})
		}
		if category == section.category {
			text += "\n" + bold(escapeHTML(h.Texts.Get(section.titleKey, locale))) + "\n" + h.Texts.Get(section.titleKey+"_hint", locale)
			rows = section.rows
		}
	}
	if dmContext && controls.settings && category == "" {
		rows = append(rows, []InlineButton{button(h.Texts.Get("settings.apply_all", locale), "bulk:menu")})
	}
	back := "menu:main"
	if category != "" {
		back = "settings:root"
	}
	rows = append(rows, []InlineButton{h.backButton(locale, back)})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

type settingsSection struct {
	category, titleKey string
	rows               [][]InlineButton
}

func (h *UpdateHandler) settingsSections(settings chat.Settings, controls panelControls) []settingsSection {
	locale := settings.Locale
	mode := h.Texts.Get("settings.tournaments_all", locale)
	if settings.DefaultTopTierOnly {
		mode = h.Texts.Get("settings.tournaments_top", locale)
	}
	tournaments := [][]InlineButton{
		{button(h.Texts.Get("settings.games", locale), "settings:games")},
		{button(h.Texts.Get("settings.tournaments_label", locale, mode), "settings:top_tier")},
		{button(h.Texts.Get("settings.auto_subscribe_label", locale, h.autoSubscribeState(settings)), "settings:auto_subscribe")},
		h.switchRow(locale, "settings.defer_matches", "settings:defer_matches", !settings.PublishMatchesImmediately),
	}
	polls := [][]InlineButton{
		{button(h.Texts.Get("notify.section.polls", locale), "settings:notifycat:polls")},
		{button(h.Texts.Get("settings.scoring", locale, h.pointsModeLabel(settings.PointsMode, locale)), "settings:scoring")},
		{button(h.Texts.Get("notify.section.ai", locale), "settings:notifycat:ai")},
		{button(h.Texts.Get("settings.ai_ranked", locale, h.settingState(settings.AIBenchmarkRanked, locale)), "settings:ai_ranked")},
		{button(h.Texts.Get("survey.title", locale), "settings:survey")},
	}
	if h.Odds != nil {
		polls = append(polls, []InlineButton{button(h.Texts.Get("odds.button", locale), "settings:odds")})
	}
	appearance := [][]InlineButton{{button(h.Texts.Get("settings.language_label", locale, h.localeName(locale, locale)), "settings:locale")}}
	if settings.GameEnabled(competition.GameCS2) {
		appearance = append(appearance, []InlineButton{button(h.flagSourceLabel(settings), "settings:flags")})
	}
	appearance = append(appearance, []InlineButton{button(h.Texts.Get("notify.section.appearance", locale), "settings:notifycat:appearance")}, []InlineButton{button(h.Texts.Get("notify.section.experimental", locale), "settings:notifycat:experimental")})
	access := []InlineButton{button(h.Texts.Get("settings.moderators", locale), "settings:moderators")}
	if controls.stats {
		access = append(access, button(h.Texts.Get("settings.history", locale), "settings:history"))
	}
	return []settingsSection{
		{"tournaments", "settings.section_tournaments", tournaments},
		{"polls", "settings.section_polls", polls},
		{"messages", "settings.section_messages", [][]InlineButton{
			{button(h.Texts.Get("settings.notifications", locale), "settings:notify")},
			{button(h.Texts.Get("settings.match_updates", locale, h.settingState(settings.MatchUpdatesImmediate, locale)), "settings:match_updates")},
			{button(h.Texts.Get("settings.timezone_label", locale, settings.Timezone), "settings:timezone")},
			{button(h.Texts.Get("settings.stream_language_label", locale, h.localeName(settings.StreamLocale(), locale)), "settings:stream_language")},
		}},
		{"results", "settings.section_results", [][]InlineButton{
			{button(h.Texts.Get("settings.notification_mode", locale, h.reportLabel("notification_mode", int(settings.NotificationMode), locale)), "settings:notification_mode")},
			{button(h.Texts.Get("settings.result_format", locale, h.Texts.Get(ternary(settings.ResultPlainText, "settings.result_text", "settings.result_table"), locale)), "settings:result_format")},
			{button(h.Texts.Get("settings.result_size", locale, h.resultSizeLabel(settings)), "settings:result_size")},
			{button(h.Texts.Get("settings.event_table", locale, h.reportLabel("event_table", int(settings.EventTableMode), locale)), "settings:event_table")},
			{button(h.Texts.Get("settings.result_lists", locale, h.resultListVisibilityLabel(settings.ResultListVisibility, locale)), "settings:result_lists")},
		}},
		{"appearance", "settings.section_appearance", appearance},
		{"access", "settings.section_access", [][]InlineButton{access}},
	}
}

// gameLabelKey maps a GameCode to its i18n key — the only place that
// mapping is spelled out, so gamesView and any future per-game copy agree.
func gameLabelKey(code competition.GameCode) string {
	switch code {
	case competition.GameCS2:
		return "game.cs2"
	case competition.GameDota2:
		return "game.dota2"
	default:
		return "game.unknown"
	}
}

// gameShortLabelKey is gameLabelKey's compact counterpart, for the places
// the game is named inline next to something else ("🏆 CS Major · CS2")
// rather than standing alone as a heading.
func gameShortLabelKey(code competition.GameCode) string {
	return gameLabelKey(code) + "_short"
}

// autoSubscribeState summarises the setting for the menu row: "on"/"off"
// while the chat follows a single game — naming it there would only repeat
// what the row above already says — and the names of the games it is on for
// once there are several, which is the whole point of splitting it.
func (h *UpdateHandler) autoSubscribeState(settings chat.Settings) string {
	on := make([]string, 0, len(settings.EnabledGames))
	for _, code := range settings.EnabledGames {
		if settings.AutoSubscribesTo(code) {
			on = append(on, h.Texts.Get(gameShortLabelKey(code), settings.Locale))
		}
	}
	if len(on) == 0 {
		return h.Texts.Get("settings.auto_subscribe_off", settings.Locale)
	}
	if len(settings.EnabledGames) < 2 {
		return h.Texts.Get("settings.auto_subscribe_on", settings.Locale)
	}
	return strings.Join(on, ", ")
}

// autoSubscribeView is the per-game screen, shown only once a chat follows
// more than one game: with a single game there is nothing to split, and the
// menu row toggles it in place instead of spending a tap on a screen with
// one button on it.
func (h *UpdateHandler) autoSubscribeView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	rows := make([][]InlineButton, 0, len(settings.EnabledGames)+1)
	for _, code := range settings.EnabledGames {
		mark := "⬜️ "
		if settings.AutoSubscribesTo(code) {
			mark = "✅ "
		}
		rows = append(rows, []InlineButton{button(mark+h.Texts.Get(gameLabelKey(code), settings.Locale), "settings:auto_subscribe:"+string(code))})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "settings:section:tournaments")})
	text := bold(h.Texts.Get("settings.auto_subscribe_title", settings.Locale)) + "\n" +
		h.Texts.Get("settings.auto_subscribe_hint", settings.Locale)
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

// flagSourceLabel is the settings-menu row for the country flag beside a
// team name.
//
// A chat setting, unlike the crest source: flags are rendered in the poll
// and in the schedule, in the room, for everybody at once. Crests are only
// ever seen in the Mini App, which one person opens alone — so that one
// belongs to the person (see chat.Repository.PrefersHLTVLogos).
func (h *UpdateHandler) flagSourceLabel(settings chat.Settings) string {
	state := h.Texts.Get("settings.logos_provider", settings.Locale)
	if settings.PreferHLTVFlags {
		state = h.Texts.Get("settings.logos_hltv", settings.Locale)
	}
	return h.Texts.Get("settings.flags_label", settings.Locale, state)
}

// gamesView lists every supported game as a toggle — a chat starts with
// none enabled (see chat_enabled_game's migration), so this is also the
// only place a chat ever turns one on for the first time.
func (h *UpdateHandler) gamesView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	rows := make([][]InlineButton, 0, len(competition.Games)+1)
	for _, code := range competition.Games {
		mark, action := "⬜️ ", "on"
		if settings.GameEnabled(code) {
			mark, action = "✅ ", "review"
		}
		label := mark + h.Texts.Get(gameLabelKey(code), settings.Locale)
		rows = append(rows, []InlineButton{button(label, "settings:games:"+action+":"+string(code))})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "settings:section:tournaments")})
	text := bold(h.Texts.Get("settings.games_title", settings.Locale))
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

// moderatorName resolves a moderator's stored display name so the history
// records who was removed rather than a bare numeric id. Falls back to the
// id when the row is already gone or unreadable — a best-effort label for a
// best-effort log.
func (h *UpdateHandler) moderatorName(ctx context.Context, chatID common.ChatID, userID common.UserID) string {
	mods, err := h.Chats.ListModerators(ctx, chatID)
	if err != nil {
		return userID.String()
	}
	for _, mod := range mods {
		if mod.UserID == userID && strings.TrimSpace(mod.DisplayName) != "" {
			return mod.DisplayName
		}
	}
	return userID.String()
}

// adminActionKinds enumerates every chat.AdminAction.Kind this handler
// writes. It exists so the i18n parity test can check that each one has a
// label in both bundles — historyKindKey composes its key at runtime, which
// the bundle scanner can't see. Adding a logAdminAction call site without
// adding its kind here fails that test.
var adminActionKinds = []string{
	"subscribe", "unsubscribe", "locale", "timezone", "miniapp_settings",
	"result_leaderboard_size", "top_tier", "auto_subscribe", "stream_language", "notify", "quiet_hours", "logo_source", "flag_source", "games", "event_topic", "moderator_added", "moderator_removed",
	// stream_announce is retired as a call site — the switch moved into
	// the notifications screen — but rows written under it are still in
	// the history, and a label they no longer have would read as a bug.
	"stream_announce", "defer_matches",
	"result_format", "event_table", "notification_mode", "result_lists", "match_updates", "ai_ranked", "scoring", "moderator_permissions_changed", "invitation_created", "invitation_revoked", "invitation_accepted",
}

func historyKindKey(kind string) string { return "history.kind." + kind }

// historyView answers "who changed this, and when?" — the question that
// became unanswerable once administration moved out of the group and into
// each manager's private chat with the bot.
func (h *UpdateHandler) historyView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	back := InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(settings.Locale, "settings:section:access")}}}
	if h.AdminActions == nil {
		// Distinct from "no history yet" (below): this deployment has no
		// AdminActionLog wired at all, which is a configuration gap, not a
		// chat that hasn't had any admin activity.
		return newValidationError("admin action history is not configured")
	}
	actions, err := h.AdminActions.Recent(ctx, settings.ChatID, chat.AdminActionHistorySize)
	if err != nil {
		return err
	}
	if len(actions) == 0 {
		return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("history.empty", settings.Locale)), &back)
	}
	loc := chatZone(settings)
	lines := make([]string, 0, len(actions))
	for _, action := range actions {
		line := "• " + code(action.CreatedAt.In(loc).Format("02.01 15:04")) + " " + h.Texts.Get(historyKindKey(action.Kind), settings.Locale)
		if strings.TrimSpace(action.Detail) != "" {
			line += " — " + bold(escapeHTML(truncate(action.Detail, 40)))
		}
		lines = append(lines, line+"\n  <i>"+escapeHTML(actorLabel(action))+"</i>")
	}
	text := bold(h.Texts.Get("history.title", settings.Locale)) + "\n\n" + strings.Join(lines, "\n")
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &back)
}

// actorLabel names who acted, falling back to the numeric id for someone
// whose display name was never captured (an anonymous group admin, say).
func actorLabel(action chat.AdminAction) string {
	if name := strings.TrimSpace(action.ActorName); name != "" {
		return name
	}
	return action.ActorID.String()
}

// moderatorsView, the moderator card, the permission wizard, participant
// picking and invitation screens live in screens_moderators.go.

func (h *UpdateHandler) resultSizeLabel(settings chat.Settings) string {
	if settings.ResultLeaderboardSize == -1 {
		return h.Texts.Get("settings.result_all", settings.Locale)
	}
	size := settings.ResultLeaderboardSize
	if size == 0 {
		size = 5
	}
	return strconv.Itoa(size)
}

func (h *UpdateHandler) resultSizeView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	var choices []InlineButton
	current := settings.ResultLeaderboardSize
	if current == 0 {
		current = 5
	}
	for _, size := range []int{5, 10, 15, -1} {
		choice := settings
		choice.ResultLeaderboardSize = size
		label := h.resultSizeLabel(choice)
		if size == current {
			label = "✅ " + label
		}
		choices = append(choices, button(label, "settings:result_size:"+strconv.Itoa(size)))
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("settings.result_size_help", settings.Locale)), &InlineKeyboard{InlineKeyboard: [][]InlineButton{choices, {h.backButton(settings.Locale, "settings:section:results")}}})
}

func (h *UpdateHandler) setResultSize(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, raw string) (bool, error) {
	size, err := strconv.Atoi(raw)
	if err != nil || (size != 5 && size != 10 && size != 15 && size != -1) {
		return false, newValidationError("invalid leaderboard size")
	}
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		next.ResultLeaderboardSize = size
		return true
	})
	if err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "result_leaderboard_size", h.resultSizeLabel(saved))
	if err := h.toast(ctx, cb.ID, h.Texts.Get("settings.result_saved", settings.Locale)); err != nil {
		return false, err
	}
	return true, h.resultSizeView(ctx, target, saved)
}

type settingsCategoryKey struct{}

// Callback names identify the section even for keyboards sent before the split.
func settingsCategoryForCallback(data string) string {
	for _, category := range []struct {
		name    string
		actions []string
	}{
		{"tournaments", []string{"games", "top_tier", "auto_subscribe", "defer_matches"}},
		{"polls", []string{"odds", "scoring", "exact_tiebreak", "ai_ranked", "survey", "notifycat:polls", "notifycat:ai"}},
		{"messages", []string{"notify", "match_updates", "quiet", "quiet_silent", "timezone", "tz", "stream_language"}},
		{"results", []string{"result_format", "result_size", "result_lists", "event_table", "notification_mode"}},
		{"appearance", []string{"locale", "flags", "notifycat:appearance", "notifycat:experimental"}},
		{"access", []string{"moderators", "history"}},
	} {
		if data == "settings:section:"+category.name {
			return category.name
		}
		for _, action := range category.actions {
			prefix := "settings:" + action
			if data == prefix || strings.HasPrefix(data, prefix+":") {
				return category.name
			}
		}
	}
	return ""
}

func (h *UpdateHandler) settingState(on bool, locale common.LocaleCode) string {
	return h.Texts.Get(ternary(on, "settings.on", "settings.off"), locale)
}

func (h *UpdateHandler) toggleResultFormat(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings) (bool, error) {
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		next.ResultPlainText = !next.ResultPlainText
		return true
	})
	if err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "result_format", ternary(saved.ResultPlainText, "TEXT", "TABLE"))
	return false, h.settingsView(ctx, target, saved, false)
}

func (h *UpdateHandler) toggleMatchUpdates(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings) (bool, error) {
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		next.MatchUpdatesImmediate = !next.MatchUpdatesImmediate
		return true
	})
	if err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "match_updates", h.settingState(saved.MatchUpdatesImmediate, saved.Locale))
	return false, h.settingsView(ctx, target, saved, false)
}

func (h *UpdateHandler) toggleAIRanked(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings) (bool, error) {
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		next.AIBenchmarkRanked = !next.AIBenchmarkRanked
		return true
	})
	if err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "ai_ranked", h.settingState(saved.AIBenchmarkRanked, saved.Locale))
	return false, h.settingsView(ctx, target, saved, false)
}

func (h *UpdateHandler) ruleButton(name string, on bool, locale common.LocaleCode) InlineButton {
	key := ternary(name == "quiet_silent", "settings.quiet_silent", "settings.exact_tiebreak")
	label := h.Texts.Get(key, locale, h.settingState(on, locale))
	return button(label, "settings:"+name+":"+ternary(on, "off", "on"))
}

func (h *UpdateHandler) setDeliveryOrRankRule(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	key, state, ok := strings.Cut(strings.TrimPrefix(data, "settings:"), ":")
	if !ok || (state != "on" && state != "off") || (key != "exact_tiebreak" && key != "quiet_silent") {
		return false, newValidationError("invalid setting")
	}
	on := state == "on"
	var changed bool
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		field := &next.ExactTiebreak
		if key == "quiet_silent" {
			field = &next.QuietSilent
		}
		changed = *field != on
		*field = on
		return changed
	})
	if err != nil {
		return false, err
	}
	if changed {
		h.logAdminAction(ctx, saved.ChatID, &cb.From, key, h.settingState(on, saved.Locale))
	}
	if key == "quiet_silent" {
		return false, h.quietHoursView(ctx, target, saved)
	}
	return false, h.pointsModeView(ctx, target, saved)
}
