package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

// Screens that only exist in a private conversation with the bot: the
// personal statistics family, the chat picker, and the deep links that
// hand a group's admin panel off to a DM.

// managedChatsMenu lists every chat the user has passed a manager/admin
// check in, most-recently-confirmed first — tapping one live-reverifies
// and opens its admin panel (openManagedChat). Entries can be stale (the
// user may have since lost the rights that put them here); a stale one
// fails openManagedChat's live recheck with a clear denial rather
// than silently doing nothing.
func (h *UpdateHandler) managedChatsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, backData string) error {
	ctx = withCallbackScope(ctx, callbackScope{})
	chats, err := h.Chats.ManagedChatSummaries(ctx, userID)
	if err != nil {
		return err
	}
	back := []InlineButton{h.backButton(locale, backData)}
	if len(chats) == 0 {
		return h.respond(ctx, target, h.Texts.Get("dm.no_managed_chats", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}
	rows := make([][]InlineButton, 0, len(chats)+1)
	for _, c := range chats {
		rows = append(rows, []InlineButton{button("👥 "+truncate(c.Title, 40), cbManageOpen(c.ChatID))})
	}
	rows = append(rows, back)
	return h.respond(ctx, target, h.Texts.Get("dm.managed_chats_title", locale), &InlineKeyboard{InlineKeyboard: rows})
}

// openManagedChat live-reverifies the caller still manages targetChatID,
// points their DM session at it, and renders its admin home — the shared
// landing step for both the "/start admin_<id>" deep link and picking a
// chat from managedChatsMenu.
func (h *UpdateHandler) openManagedChat(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, targetChatID common.ChatID) error {
	denied := func() error {
		kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, "hub:admin:groups")}}}
		return h.respond(ctx, target, h.Texts.Get("dm.admin_denied", locale), &kb)
	}
	if err := h.requireManager(ctx, targetChatID, userID); err != nil {
		if errors.Is(err, chat.ErrAccessDenied) {
			return denied()
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.IsBotRemovedFromChat() {
			// The live recheck itself failed because the bot is no longer
			// in the chat at all — this is exactly the stale entry that
			// used to hang here. Prune it like handleMyChatMember would
			// have, then deny like any other lost access, instead of
			// bubbling an error the caller can only repeat forever.
			if settings, findErr := h.Chats.Find(ctx, targetChatID); findErr == nil && settings != nil && settings.Active {
				_, _ = chat.ChangeSettings(ctx, h.Chats, *settings, func(next *chat.Settings) bool {
					next.Active = false
					return true
				})
			}
			return denied()
		}
		return err
	}
	settings, err := h.Chats.Find(ctx, targetChatID)
	if err != nil {
		return err
	}
	if settings == nil {
		return denied()
	}
	if p := surfaceFrom(ctx); p != nil && p.menu != nil {
		p.managedChat = &targetChatID
	} else if err := h.Chats.SetDMSession(ctx, userID, targetChatID); err != nil {
		loggerFrom(ctx, h.Log).Warn("dm session save failed", "userId", userID.Value, "chatId", targetChatID.Value, "error", err)
	}
	// Every button on this panel — and on every screen reachable from it —
	// carries the chat it belongs to, so opening another chat's panel later
	// doesn't repoint this one.
	return h.menu(withCallbackScope(ctx, chatScope(targetChatID)), target, *settings, true)
}

const privateChatsPageSize = 8

// privateStatsMenu is the personal root for voters with no managed chats or operator
// access, so it includes Settings and Help.
//
// People who can reach the mode hub get a back button instead; Settings and Help
// already live on that hub.
func (h *UpdateHandler) hasHubAccess(ctx context.Context, userID common.UserID) (bool, error) {
	managesAnyChat, err := h.Chats.HasManagedChat(ctx, userID)
	if err != nil {
		return false, err
	}
	return managesAnyChat || h.isTeamMatchOperator(ctx, userID), nil
}

func (h *UpdateHandler) privateStatsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	hubAccess, err := h.hasHubAccess(ctx, userID)
	if err != nil {
		return err
	}
	return h.renderPrivateStatsMenu(ctx, target, userID, locale, hubAccess)
}

func (h *UpdateHandler) renderPrivateStatsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, hubAccess bool) error {

	// A fixed set of destinations regardless of how much data the person
	// has: each one (Results, Form, Bets) renders its own empty state when
	// there is nothing to show yet, so this screen never has to branch on
	// it. That is what keeps it a stable list of "what can I open" instead
	// of a message whose shape changes with the data behind it.
	//
	// Group management is deliberately absent: it is a mode of its own and
	// lives on the hub (modeHub's "hub:admin"), which the back row below
	// returns to. Repeating it here offered it to everyone, including the
	// majority who manage nothing and would only reach an empty list.
	rows := [][]InlineButton{
		{button(h.Texts.Get("private.results", locale), "pstats:results")},
		{button(h.Texts.Get("insights.title", locale), "pstats:insights")},
		{button(h.Texts.Get("private.bets", locale), "pstats:bets:0")},
		{button(h.Texts.Get("private.achievements", locale), "pstats:achievements")},
	}
	if h.Odds != nil {
		rows = append(rows, []InlineButton{button(h.Texts.Get("odds.contests", locale), "odds:mine")})
	}
	if row := h.miniAppRow(ctx, userID, locale); row != nil {
		rows = append(rows, row)
	}
	if !hubAccess {
		// This screen is this person's actual root (no hub exists above
		// it), so Settings and Help live here rather than nowhere.
		rows = append(rows,
			[]InlineButton{button(h.Texts.Get("private.settings", locale), "pstats:settings")},
			[]InlineButton{button(h.Texts.Get("menu.help", locale), "pstats:help")},
		)
	} else {
		rows = append(rows, []InlineButton{h.backButton(locale, "hub:root")})
	}
	return h.respond(ctx, target, h.Texts.Get("private.cabinet_choose", locale), &InlineKeyboard{InlineKeyboard: rows})
}

// privateResultsMenu renders the periods a person has data for: the latest
// month and year, all time, another period, and the per-chat breakdown.
// Split out from privateStatsMenu so the personal cabinet's root reads as a
// short list of destinations instead of a mixture of navigation and period
// buttons — this is the screen "Выберите период" describes.
func (h *UpdateHandler) privateResultsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	personal, err := h.personalScoring()
	if err != nil {
		return err
	}
	available, err := personal.AvailableUserMonths(ctx, userID)
	if err != nil {
		return err
	}
	back := h.backButton(locale, "pstats:menu")
	if len(available) == 0 {
		rows := [][]InlineButton{{back}}
		return h.respond(ctx, target, h.Texts.Get("private.stats_empty", locale), &InlineKeyboard{InlineKeyboard: rows})
	}

	latest := available[0]
	latestMonthLabel := fmt.Sprintf("%s %d", shortMonthName(latest.Month, locale), latest.Year)
	rows := [][]InlineButton{
		{button("📅 "+latestMonthLabel, fmt.Sprintf("pstats:month:%04d-%02d", latest.Year, latest.Month)), button("📆 "+strconv.Itoa(latest.Year), fmt.Sprintf("pstats:year:%d", latest.Year))},
		{button(h.Texts.Get("stats.all_time", locale), "pstats:all"), button(h.Texts.Get("stats.other_period", locale), "pstats:years")},
		{button(h.Texts.Get("private.chats", locale), "pstats:chats:0")},
		{back},
	}
	return h.respond(ctx, target, h.Texts.Get("private.stats_choose", locale), &InlineKeyboard{InlineKeyboard: rows})
}

// personalRootBack is the back target for a screen modeHub and
// privateStatsMenu both offer directly (Settings, Help) — see each's own
// hubAccess branch. Such a screen has two different parents depending on
// hubAccess, so its own back button has to follow whichever one actually
// opened it rather than always assuming privateStatsMenu: hub:root once a
// hub exists above the cabinet, pstats:menu when the cabinet is this
// person's actual root. Getting this wrong drops the reader into a screen
// they were never on — exactly what happened here before this was split out.
func (h *UpdateHandler) personalRootBack(ctx context.Context, userID common.UserID) (string, error) {
	hubAccess, err := h.hasHubAccess(ctx, userID)
	if err != nil {
		return "", err
	}
	if hubAccess {
		return "hub:root", nil
	}
	return "pstats:menu", nil
}

// privateSettingsMenu groups the person's own preferences — notifications,
// language, display name — behind one entry point, instead of each living
// as its own top-level button alongside unrelated stats/navigation actions.
func (h *UpdateHandler) privateSettingsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	back, err := h.personalRootBack(ctx, userID)
	if err != nil {
		return err
	}
	rows := [][]InlineButton{
		{button(h.Texts.Get("notify.title", locale), "notify:menu"), button(h.Texts.Get("dm.language", locale), "pstats:locale")},
		{button(h.Texts.Get("dm.timezone", locale), "pstats:timezone")},
		{button(h.Texts.Get("dm.rename", locale), "pstats:rename")},
	}
	rows = append(rows,
		[]InlineButton{button(h.Texts.Get("idea.title", locale), "idea:menu")},
		[]InlineButton{h.backButton(locale, back)},
	)
	return h.respond(ctx, target, h.Texts.Get("private.settings_title", locale), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) privateYearMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	personal, err := h.personalScoring()
	if err != nil {
		return err
	}
	available, err := personal.AvailableUserMonths(ctx, userID)
	if err != nil {
		return err
	}
	seen := map[int]bool{}
	var rows [][]InlineButton
	for _, period := range available {
		if seen[period.Year] {
			continue
		}
		seen[period.Year] = true
		rows = append(rows, []InlineButton{
			button("📆 "+strconv.Itoa(period.Year), fmt.Sprintf("pstats:year:%d", period.Year)),
			button(h.Texts.Get("stats.months_button", locale), fmt.Sprintf("pstats:months:%d", period.Year)),
		})
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "pstats:results")})
	text := bold(escapeHTML(h.Texts.Get("stats.year", locale)))
	if len(seen) == 0 {
		text += "\n\n" + h.Texts.Get("stats.empty", locale)
	}
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) privateMonthMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, year int) error {
	personal, err := h.personalScoring()
	if err != nil {
		return err
	}
	available, err := personal.AvailableUserMonths(ctx, userID)
	if err != nil {
		return err
	}
	var rows [][]InlineButton
	var row []InlineButton
	for _, period := range available {
		if period.Year != year {
			continue
		}
		row = append(row, button(shortMonthName(period.Month, locale), fmt.Sprintf("pstats:month:%04d-%02d", year, period.Month)))
		if len(row) == 3 {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "pstats:years")})
	text := bold(escapeHTML(fmt.Sprintf("%s · %d", h.Texts.Get("stats.month", locale), year)))
	if len(rows) == 1 {
		text += "\n\n" + h.Texts.Get("stats.empty", locale)
	}
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func privatePeriodName(texts *Texts, locale common.LocaleCode, period scoring.StatsPeriod) string {
	switch period.Kind {
	case scoring.PeriodYear:
		return texts.Get("stats.period_year", locale, period.Year)
	case scoring.PeriodMonth:
		return texts.Get("stats.period_month", locale, fmt.Sprintf("%s %d", shortMonthName(period.Month, locale), period.Year))
	default:
		return texts.Get("stats.period_all", locale)
	}
}

func (h *UpdateHandler) renderPrivateStats(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, period scoring.StatsPeriod) error {
	personal, err := h.personalScoring()
	if err != nil {
		return err
	}
	stats, err := personal.UserStats(ctx, userID, period)
	if err != nil {
		return err
	}
	periodName := privatePeriodName(h.Texts, locale, period)
	text := h.Texts.Get("private.stats_title", locale, escapeHTML(periodName))
	if stats == nil || stats.Predictions == 0 {
		text += "\n\n" + h.Texts.Get("stats.empty", locale)
	} else {
		// The bar mirrors "My form"'s own visual language (accuracyBar in
		// personal_insights.go) rather than inventing a second one: the
		// same percentage should look the same everywhere it appears.
		percent := stats.AccuracyPercent()
		text += "\n\n" + h.Texts.Get("private.accuracy", locale, percent) + "\n" + accuracyBar(percent)
		text += "\n\n" + h.Texts.Get("private.points", locale, stats.Points)
		text += "\n" + h.Texts.Get("private.activity", locale, stats.Predictions, stats.Tournaments)
		text += "\n" + h.Texts.Get("private.correct", locale, stats.CorrectPredictions, stats.ExactPredictions)
		text += personalAILine(h.Texts, locale, stats.AI)
		if medals := medalSummary(*stats); medals != "" {
			text += "\n\n" + h.Texts.Get("achievements.medals", locale) + "\n" + medals
		}
	}
	rows := [][]InlineButton{{h.backButton(locale, "pstats:results")}}
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) privateChatsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, page int) error {
	personal, err := h.personalScoring()
	if err != nil {
		return err
	}
	chats, err := personal.UserChatStats(ctx, userID)
	if err != nil {
		return err
	}
	if len(chats) == 0 {
		rows := [][]InlineButton{{h.backButton(locale, "pstats:results")}}
		return h.respond(ctx, target, h.Texts.Get("private.chats_title", locale)+"\n\n"+h.Texts.Get("stats.empty", locale), &InlineKeyboard{InlineKeyboard: rows})
	}

	maxPage := (len(chats) - 1) / privateChatsPageSize
	if page > maxPage {
		page = maxPage
	}
	start := page * privateChatsPageSize
	end := start + privateChatsPageSize
	if end > len(chats) {
		end = len(chats)
	}

	var rows [][]InlineButton
	for _, chatStats := range chats[start:end] {
		label := truncate(chatStats.ChatTitle, 40)
		rows = append(rows, []InlineButton{button("👥 "+label, fmt.Sprintf("pstats:chat:%d:%d", chatStats.ChatID.Value, page))})
	}
	totalPages := maxPage + 1
	if nav := paginationRow(page, totalPages, fmt.Sprintf("%d / %d", page+1, totalPages), func(p int) string {
		return fmt.Sprintf("pstats:chats:%d", p)
	}); nav != nil {
		rows = append(rows, nav)
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "pstats:results")})
	return h.respond(ctx, target, h.Texts.Get("private.chats_title", locale), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) renderPrivateChatStats(ctx context.Context, target replyTarget, userID common.UserID, chatID common.ChatID, locale common.LocaleCode, page int) error {
	personal, err := h.personalScoring()
	if err != nil {
		return err
	}
	chats, err := personal.UserChatStats(ctx, userID)
	if err != nil {
		return err
	}
	var selected *scoring.UserChatStanding
	for i := range chats {
		if chats[i].ChatID == chatID {
			selected = &chats[i]
			break
		}
	}
	if selected == nil {
		return h.privateChatsMenu(ctx, target, userID, locale, page)
	}

	text := h.Texts.Get("private.chat_title", locale, escapeHTML(selected.ChatTitle), escapeHTML(h.Texts.Get("stats.period_all", locale)))
	text += "\n\n" + h.Texts.Get("private.points", locale, selected.Points)
	text += "\n" + h.Texts.Get("private.activity", locale, selected.Predictions, selected.Tournaments)
	text += "\n" + h.Texts.Get("private.accuracy", locale, selected.AccuracyPercent())
	rows := [][]InlineButton{
		{button(h.Texts.Get("private.chat_bets", locale), betsCallback(&chatID, page, 0))},
		{h.backButton(locale, fmt.Sprintf("pstats:chats:%d", page))},
	}
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) statsDeepLink(chatID common.ChatID) (string, bool) {
	if h.BotUsername == "" {
		return "", false
	}
	return fmt.Sprintf("https://t.me/%s?start=stats_%s", h.BotUsername, strconv.FormatInt(chatID.Value, 36)), true
}

// dmDeepLink builds a t.me/<bot>?start=admin_<chatId> deep link, or
// ok=false if the bot's own username hasn't been resolved yet (see
// UpdateHandler.BotUsername).
func (h *UpdateHandler) dmDeepLink(chatID common.ChatID) (string, bool) {
	if h.BotUsername == "" {
		return "", false
	}
	return fmt.Sprintf("https://t.me/%s?start=admin_%s", h.BotUsername, strconv.FormatInt(chatID.Value, 36)), true
}

// tryRedirectToDMAdmin replies with a short "manage this in DM" pointer
// instead of performing an admin action directly in the group — the
// group-side landing point for every admin command that has a DM
// equivalent today (/events, /timezone). handled=false means BotUsername
// hasn't been resolved (shouldn't happen outside tests/a getMe outage);
// callers fall back to performing the action in-group rather than leaving
// the user with no way to act at all.
func (h *UpdateHandler) tryRedirectToDMAdmin(ctx context.Context, settings chat.Settings, topicID *int64, bodyKey string) (handled bool, err error) {
	link, ok := h.dmDeepLink(settings.ChatID)
	if !ok {
		return false, nil
	}
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{urlButton(h.Texts.Get("menu.manage_in_dm", settings.Locale), link)}}}
	return true, h.sendTextWithKeyboard(ctx, settings.ChatID, h.Texts.Get(bodyKey, settings.Locale), kb, topicID)
}

func personalAILine(texts *Texts, locale common.LocaleCode, c *common.AIComparison) string {
	if c == nil {
		return ""
	}
	return "\n\n" + texts.Get("ai.column", locale) + " · " + aiDifference(c) + "\n" + texts.Get("ai.hint", locale)
}
