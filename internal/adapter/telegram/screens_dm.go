package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

// Screens that only exist in a private conversation with the bot: the
// personal statistics family, the chat picker, and the deep links that
// hand a group's admin panel off to a DM.

func (h *UpdateHandler) managedGroups(ctx context.Context, user common.UserID) ([]chat.ManagedChatSummary, error) {
	if h.Authorization == nil {
		return nil, nil
	}
	return chat.CheckedManagedChats(ctx, h.Chats, user, func(ctx context.Context, id common.ChatID) (bool, error) {
		return h.Authorization.CanManage(ctx, id, user)
	})
}

func (h *UpdateHandler) managedChatsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, backData string) error {
	ctx = withCallbackScope(ctx, callbackScope{})
	chats, err := h.managedGroups(ctx, userID)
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
	ctx = h.Authorization.WithMenuMembership(ctx, userID)
	settings, err := h.managedGroup(ctx, targetChatID, userID)
	if errors.Is(err, chat.ErrAccessDenied) {
		common.DenyNavigation(ctx)
		kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, "hub:admin:groups")}}}
		return h.respond(withCallbackScope(ctx, callbackScope{}), target, h.Texts.Get("dm.admin_denied", locale), &kb)
	}
	if err != nil {
		return err
	}
	if p := surfaceFrom(ctx); p != nil && p.menu != nil {
		p.managedChat = &targetChatID
	} else if err := h.Chats.SetDMSession(ctx, userID, targetChatID); err != nil {
		loggerFrom(ctx, h.Log).Warn("dm session save failed")
	}
	// Every button on this panel — and on every screen reachable from it —
	// carries the chat it belongs to, so opening another chat's panel later
	// doesn't repoint this one.
	return h.menu(withCallbackScope(ctx, chatScope(targetChatID)), target, *settings, true)
}

func (h *UpdateHandler) managedGroup(ctx context.Context, id common.ChatID, user common.UserID) (*chat.Settings, error) {
	if id.Value >= 0 || h.Authorization == nil || user.Value <= 0 {
		return nil, chat.ErrAccessDenied
	}
	settings, err := h.Chats.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	if settings == nil || !settings.Active {
		return nil, chat.ErrAccessDenied
	}
	if err := h.requireManager(ctx, id, user); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.IsBotRemovedFromChat() {
			if !apiErr.isDescriptionContains("bot is not a member", "bot was kicked", "chat not found") {
				return nil, chat.ErrAccessDenied
			}
			// A restricted member list alone cannot establish that the bot was removed.
			_, _ = chat.ChangeSettings(ctx, h.Chats, *settings, func(next *chat.Settings) bool {
				next.Active = false
				return true
			})
			return nil, chat.ErrAccessDenied
		}
		return nil, err
	}
	return settings, nil
}

const privateChatsPageSize = 8

func (h *UpdateHandler) privateStatsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	ctx = h.Authorization.WithMenuMembership(ctx, userID)
	return h.personalHome(ctx, target, userID, locale, h.hasHubAccess(ctx, userID), false)
}

// The old mode picker can still be open in a Telegram conversation.
func (h *UpdateHandler) legacyPersonalMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	ctx = h.Authorization.WithMenuMembership(ctx, userID)
	return h.personalHome(ctx, target, userID, locale, false, h.hasHubAccess(ctx, userID))
}

func (h *UpdateHandler) personalHome(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, manage, legacyBack bool) error {
	rows := [][]InlineButton{
		{button(h.Texts.Get("private.results", locale), "pstats:results"), button(h.Texts.Get("insights.title", locale), "pstats:insights")},
		{button(h.Texts.Get("private.bets", locale), "pstats:bets:0"), button(h.Texts.Get("private.achievements", locale), "pstats:achievements")},
	}
	if h.Odds != nil {
		rows = append(rows, []InlineButton{button(h.Texts.Get("odds.contests", locale), "odds:mine")})
	}
	if row := h.miniAppRow(ctx, userID, locale); row != nil {
		rows = append(rows, row)
	}
	rows = append(rows, []InlineButton{button(h.Texts.Get("private.settings", locale), "pstats:settings"), button(h.Texts.Get("menu.help", locale), "pstats:help")})
	if manage {
		rows = append(rows, []InlineButton{button(h.Texts.Get("hub.admin", locale), "hub:admin")})
	}
	if legacyBack {
		rows = append(rows, []InlineButton{h.backButton(locale, "hub:root")})
	}
	return h.personalLanding(ctx, target, userID, locale, h.Texts.Get("private.cabinet_choose", locale), rows)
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

// A back target is only a hint. Opening the hub rechecks actual rights.
func (h *UpdateHandler) personalRootBack(ctx context.Context, userID common.UserID) (string, error) {
	indexed, err := h.Chats.HasManagedChat(ctx, userID)
	if err != nil {
		return "", err
	}
	if indexed || h.isTeamMatchOperator(ctx, userID) {
		return "hub:root", nil
	}
	return "pstats:menu", nil
}

func (h *UpdateHandler) privateSettingsMenu(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	back, err := h.personalRootBack(ctx, userID)
	if err != nil {
		return err
	}
	rows := [][]InlineButton{
		{button(h.Texts.Get("notify.menu_entry", locale), "notify:menu"), button(h.Texts.Get("dm.language", locale), "pstats:locale")},
		{button(h.Texts.Get("dm.timezone", locale), "pstats:timezone")},
		{button(h.Texts.Get("dm.rename", locale), "pstats:rename")},
	}
	if _, ok := h.Chats.(subscription.FavoriteRepository); ok {
		rows = append(rows, []InlineButton{button(h.Texts.Get("favorites.title", locale), "team:home")})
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

func (h *UpdateHandler) groupStartLink(chatID common.ChatID, prefix string) (string, bool) {
	if h.BotUsername == "" || chatID.Value >= 0 {
		return "", false
	}
	return fmt.Sprintf("https://t.me/%s?start=%s%s", h.BotUsername, prefix, strconv.FormatInt(chatID.Value, 36)), true
}

func (h *UpdateHandler) statsDeepLink(chatID common.ChatID) (string, bool) {
	return h.groupStartLink(chatID, statsDeepLinkPrefix)
}

func (h *UpdateHandler) dmDeepLink(chatID common.ChatID) (string, bool) {
	return h.groupStartLink(chatID, adminDeepLinkPrefix)
}

func (h *UpdateHandler) privateGroupLinks(settings chat.Settings) []InlineButton {
	personal, ok := h.groupStartLink(settings.ChatID, playerDeepLinkPrefix)
	if !ok {
		return nil
	}
	manage, _ := h.dmDeepLink(settings.ChatID)
	return []InlineButton{
		urlButton(h.Texts.Get("menu.my_matches", settings.Locale), personal),
		urlButton(h.Texts.Get("menu.manage_in_dm", settings.Locale), manage),
	}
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
