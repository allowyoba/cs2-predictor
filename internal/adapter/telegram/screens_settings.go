package telegram

import (
	"context"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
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

func (h *UpdateHandler) settingsView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	dmContext := target.chatID.Value > 0
	locale := settings.Locale
	category, _ := ctx.Value(settingsCategoryKey{}).(string)
	controls, err := h.visibleControls(ctx, target, settings.ChatID)
	if err != nil {
		return err
	}
	sections := h.settingsSections(settings, controls)
	text := bold(h.Texts.Get("menu.settings", locale))
	back := "g:home"
	if dmContext {
		back = "admin:return"
	}
	var rows [][]InlineButton
	if category == "" && len(settings.EnabledGames) == 0 && controls.settings {
		text += "\n" + h.Texts.Get("menu.setup_games", locale)
		rows = append(rows, []InlineButton{button(h.Texts.Get("settings.games", locale), "cfg:games")})
	}
	for _, section := range sections {
		if len(section.rows) == 0 {
			continue
		}
		if category == "" {
			rows = append(rows, []InlineButton{button(h.Texts.Get(section.titleKey, locale), "cfg:section:"+section.category)})
			continue
		}
		if category == section.category {
			text = bold(h.Texts.Get(section.titleKey, locale)) + "\n" + h.Texts.Get(section.titleKey+"_hint", locale)
			rows = section.rows
			if !dmContext && category == "results" {
				rows = rows[:len(rows)-1]
			}
			back = "cfg:root"
			break
		}
	}
	if len(rows) == 0 {
		return chat.ErrAccessDenied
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
	var tournaments [][]InlineButton
	if controls.events {
		tournaments = append(tournaments, []InlineButton{button(h.Texts.Get("menu.events", locale), "admin:events")})
	}
	if controls.matches {
		tournaments = append(tournaments, []InlineButton{button(h.Texts.Get("targets.menu_entry", locale), "admin:targets")})
	}
	if controls.settings {
		tournaments = append(tournaments, [][]InlineButton{
			{button(h.Texts.Get("settings.games", locale), "cfg:games")},
			{button(h.Texts.Get("settings.tournaments_label", locale, mode), settingAction("top_tier", settings.DefaultTopTierOnly))},
			{button(h.Texts.Get("settings.auto_subscribe_label", locale, h.autoSubscribeState(settings)), autoSubscribeAction(settings))},
			h.switchRow(locale, "settings.defer_matches", settingAction("defer_matches", !settings.PublishMatchesImmediately), !settings.PublishMatchesImmediately),
		}...)
	}
	polls := [][]InlineButton{
		{button(h.Texts.Get("notify.section.polls", locale), "cfg:notifycat:polls")},
		{button(h.Texts.Get("settings.scoring", locale, h.pointsModeLabel(settings.PointsMode, locale)), "cfg:scoring")},
		{button(h.Texts.Get("notify.section.ai", locale), "cfg:notifycat:ai")},
		{button(h.Texts.Get("settings.ai_ranked", locale, h.settingState(settings.AIBenchmarkRanked, locale)), settingAction("ai_ranked", settings.AIBenchmarkRanked))},
	}
	if h.Odds != nil {
		polls = append(polls, []InlineButton{button(h.Texts.Get("odds.button", locale), "cfg:odds")})
	}
	appearance := [][]InlineButton{h.groupLanguageRow(settings, false)}
	if settings.GameEnabled(competition.GameCS2) {
		appearance = append(appearance, []InlineButton{button(h.flagSourceLabel(settings), settingAction("flags", settings.PreferHLTVFlags))})
	}
	appearance = append(appearance, []InlineButton{button(h.Texts.Get("notify.section.appearance", locale), "cfg:notifycat:appearance")}, []InlineButton{button(h.Texts.Get("notify.section.experimental", locale), "cfg:notifycat:experimental")})
	access := []InlineButton{button(h.Texts.Get("settings.moderators", locale), "cfg:moderators")}
	if controls.stats {
		access = append(access, button(h.Texts.Get("settings.history", locale), "cfg:history"))
	}
	sections := []settingsSection{{"tournaments", "settings.section_tournaments", tournaments}}
	accessSection := settingsSection{"access", "settings.section_access", [][]InlineButton{access}}
	if !controls.settings {
		return append(sections, accessSection)
	}
	surveys := [][]InlineButton{}
	if controls.admin {
		surveys = append(surveys, []InlineButton{button(h.Texts.Get("setup.title", locale), "ask:pick:0")})
	}
	surveys = append(surveys, []InlineButton{button(h.Texts.Get("survey.title", locale), "cfg:survey")})
	return append(sections, []settingsSection{
		{"polls", "settings.section_polls", polls},
		{"appearance", "settings.section_appearance", appearance},
		{"messages", "settings.section_messages", [][]InlineButton{
			{button(h.Texts.Get("settings.notifications", locale), "cfg:notify")},
			{button(h.Texts.Get("settings.match_updates", locale, h.settingState(settings.MatchUpdatesImmediate, locale)), settingAction("match_updates", settings.MatchUpdatesImmediate))},
			{button(h.Texts.Get("settings.timezone_label", locale, settings.Timezone), "cfg:timezone")},
			h.groupLanguageRow(settings, true),
		}},
		{"surveys", "settings.section_surveys", surveys}, accessSection,
		{"results", "settings.section_results", [][]InlineButton{
			{button(h.Texts.Get("settings.notification_mode", locale, h.reportLabel("notification_mode", int(settings.NotificationMode), locale)), "cfg:notification_mode")},
			{button(h.Texts.Get("settings.result_format", locale, h.Texts.Get(ternary(settings.ResultPlainText, "settings.result_text", "settings.result_table"), locale)), settingAction("result_format", settings.ResultPlainText))},
			{button(h.Texts.Get("settings.result_size", locale, h.resultSizeLabel(settings)), "cfg:result_size")},
			{button(h.Texts.Get("settings.event_table", locale, h.reportLabel("event_table", int(settings.EventTableMode), locale)), "cfg:event_table")},
			{button(h.Texts.Get("settings.result_lists", locale, h.resultListVisibilityLabel(settings.ResultListVisibility, locale)), "cfg:result_lists")},
			{button(h.Texts.Get("settings.apply_all", locale), "copy:menu")},
		}}}...)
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

func autoSubscribeAction(settings chat.Settings) string {
	if len(settings.EnabledGames) != 1 {
		return "cfg:auto_subscribe"
	}
	game := settings.EnabledGames[0]
	return settingAction("auto_subscribe:"+string(game), settings.AutoSubscribesTo(game))
}

func (h *UpdateHandler) autoSubscribeView(ctx context.Context, target replyTarget, settings chat.Settings) error {
	rows := make([][]InlineButton, 0, len(settings.EnabledGames)+1)
	for _, code := range settings.EnabledGames {
		mark := "⬜️ "
		if settings.AutoSubscribesTo(code) {
			mark = "✅ "
		}
		rows = append(rows, []InlineButton{button(mark+h.Texts.Get(gameLabelKey(code), settings.Locale), settingAction("auto_subscribe:"+string(code), settings.AutoSubscribesTo(code)))})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "cfg:section:tournaments")})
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
		rows = append(rows, []InlineButton{button(label, "cfg:games:"+action+":"+string(code))})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "cfg:section:tournaments")})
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
	back := InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(settings.Locale, "cfg:section:access")}}}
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
		choices = append(choices, button(label, "cfg:result_size:"+strconv.Itoa(size)))
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("settings.result_size_help", settings.Locale)), &InlineKeyboard{InlineKeyboard: [][]InlineButton{choices, {h.backButton(settings.Locale, "cfg:section:results")}}})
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
	switch {
	case strings.HasPrefix(data, "ask:"):
		return "surveys"
	case strings.HasPrefix(data, "copy:"):
		return "results"
	case data == "admin:events" || data == "admin:targets":
		return "tournaments"
	}
	for _, category := range []struct {
		name    string
		actions []string
	}{
		{"tournaments", []string{"games", "top_tier", "auto_subscribe", "defer_matches"}},
		{"polls", []string{"odds", "scoring", "exact_tiebreak", "ai_ranked", "notifycat:polls", "notifycat:ai"}},
		{"messages", []string{"notify", "pref", "match_updates", "quiet", "quiet_silent", "timezone", "tz", "stream_language"}},
		{"results", []string{"result_format", "result_size", "result_lists", "event_table", "notification_mode"}},
		{"appearance", []string{"locale", "flags", "notifycat:appearance", "notifycat:experimental"}},
		{"access", []string{"moderators", "history"}}, {"surveys", []string{"survey"}},
	} {
		if data == "cfg:section:"+category.name {
			return category.name
		}
		for _, action := range category.actions {
			prefix := "cfg:" + action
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

func settingAction(key string, current bool) string {
	return "cfg:" + key + ":" + ternary(current, "off", "on")
}

func (h *UpdateHandler) ruleButton(name string, on bool, locale common.LocaleCode) InlineButton {
	key := ternary(name == "quiet_silent", "settings.quiet_silent", "settings.exact_tiebreak")
	label := h.Texts.Get(key, locale, h.settingState(on, locale))
	return button(label, settingAction(name, on))
}

func applyGroupRule(next *chat.Settings, key string, on bool) bool {
	var field *bool
	value := on
	switch key {
	case "quiet_silent":
		field = &next.QuietSilent
	case "exact_tiebreak":
		field = &next.ExactTiebreak
	case "top_tier":
		field = &next.DefaultTopTierOnly
	case "flags":
		field = &next.PreferHLTVFlags
	case "defer_matches":
		field = &next.PublishMatchesImmediately
		value = !on
	case "match_updates":
		field = &next.MatchUpdatesImmediate
	case "ai_ranked":
		field = &next.AIBenchmarkRanked
	case "result_format":
		field = &next.ResultPlainText
	default:
		return false
	}
	changed := *field != value
	*field = value
	return changed
}

func (h *UpdateHandler) setGroupRule(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	key, state, ok := strings.Cut(strings.TrimPrefix(data, "cfg:"), ":")
	if !ok || (state != "on" && state != "off") {
		return false, newValidationError("invalid setting")
	}
	on := state == "on"
	var changed bool
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		changed = applyGroupRule(next, key, on)
		return changed
	})
	if err != nil {
		return false, err
	}
	if changed {
		kind, state := key, h.settingState(on, saved.Locale)
		var toast string
		switch key {
		case "flags":
			kind, state = "flag_source", ternary(on, "hltv", "provider")
			toast = "✅ " + h.Texts.Get(ternary(on, "settings.logos_hltv", "settings.logos_provider"), saved.Locale)
		case "top_tier":
			state = tournamentMode(on, saved.Locale)
			toast = topTierToastText(h.Texts, saved)
		case "result_format":
			state = ternary(on, "TEXT", "TABLE")
		case "defer_matches":
			state = h.Texts.Get(ternary(on, "settings.auto_subscribe_on", "settings.auto_subscribe_off"), saved.Locale)
		}
		h.logAdminAction(ctx, saved.ChatID, &cb.From, kind, state)
		if toast != "" {
			if err := h.toast(ctx, cb.ID, toast); err != nil {
				return false, err
			}
			return true, h.settingsView(ctx, target, saved)
		}
	}
	switch key {
	case "quiet_silent":
		return false, h.quietHoursView(ctx, target, saved)
	case "exact_tiebreak":
		return false, h.pointsModeView(ctx, target, saved)
	default:
		return false, h.settingsView(ctx, target, saved)
	}
}

func (h *UpdateHandler) groupLanguageRow(s chat.Settings, stream bool) []InlineButton {
	key, current, label := "locale", s.Locale, "settings.language_label"
	if stream {
		key, current, label = "stream_language", s.StreamLocale(), "settings.stream_short"
	}
	var row []InlineButton
	for _, lang := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		text := h.Texts.Get(label, s.Locale, string(lang))
		if current == lang {
			text = "✓ " + text
		}
		row = append(row, button(text, "cfg:"+key+":"+string(lang)))
	}
	return row
}
