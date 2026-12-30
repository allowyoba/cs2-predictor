package telegram

import (
	"context"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func dashboardName(s string, limit int) string {
	return truncate(strings.Join(strings.Fields(s), " "), limit)
}

func dashboardRoute(action string, id common.ChatID) string {
	if id.Value == 0 {
		return "d:" + action
	}
	return "d:" + action + ":" + playerGroupKey(id)
}

func (h *UpdateHandler) dashboard(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, id common.ChatID) error {
	if target.chatID.Value != user.Value || user.Value <= 0 {
		return chat.ErrAccessDenied
	}
	ctx = h.Authorization.WithMenuMembership(ctx, user)
	limited, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	view, err := h.playerView(limited, user, id, 0, false)
	title := h.Texts.Get("private.cabinet_choose", locale)
	var rows [][]InlineButton
	switch {
	case err != nil:
		title += "\n" + h.Texts.Get("dashboard.retry", locale) + "\n" + h.Texts.Get("dashboard.available", locale)
		rows = append(rows, []InlineButton{button(h.Texts.Get("day.refresh", locale), dashboardRoute("home", id))})
	case view != nil:
		id = view.group.ChatID
		summary, actions := h.playerSummary(view, locale, bold(escapeHTML(dashboardName(view.group.Title, 50))))
		title += "\n" + summary
		rows = actions
	case id.Value != 0:
		return h.unavailableGroup(ctx, target, locale)
	default:
		if text, url := h.pendingPollLink(ctx, user, locale); url != "" {
			title += "\n" + text
			rows = append(rows, []InlineButton{primaryLink(h.Texts.Get("day.vote", locale), url)})
		} else {
			title += "\n" + h.Texts.Get("dashboard.no_group", locale) + "\n" + h.Texts.Get("day.start", locale)
		}
	}
	entry := func(key, action string) InlineButton {
		return button(h.Texts.Get(key, locale), dashboardRoute(action, id))
	}
	rows = append(rows, []InlineButton{entry("dashboard.matches", "matches"), entry("dashboard.predictions", "predictions")}, []InlineButton{entry("menu.stats", "rank"), entry("dashboard.events", "events")})
	if row := h.miniAppRow(ctx, user, locale, id); len(row) > 0 {
		rows = append(rows, row)
	}
	rows = append(rows, []InlineButton{entry("dashboard.profile", "profile"), entry("private.settings", "settings")})
	return h.respond(ctx, target, title, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) dashboardAction(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, data string) error {
	if target.chatID.Value != user.Value || user.Value <= 0 {
		return chat.ErrAccessDenied
	}
	action, token, scoped := strings.Cut(strings.TrimPrefix(data, "d:"), ":")
	var id common.ChatID
	if scoped {
		n, err := strconv.ParseInt(token, 36, 64)
		if err != nil || n >= 0 {
			return newValidationError("invalid dashboard group")
		}
		id.Value = n
	}
	switch action {
	case "home":
		return h.dashboard(ctx, target, user, locale, id)
	case "profile":
		return h.dashboardProfile(ctx, target, user, locale, id)
	case "settings":
		return h.privateSettingsMenu(withCallbackScope(ctx, callbackScope{origin: id.Value}), target, user, locale)
	case "predictions":
		return h.openPlayerDay(ctx, target, user, locale, id, 0, false)
	case "matches", "rank", "events":
		return h.dashboardGroup(ctx, target, user, locale, id, action)
	default:
		return newValidationError("unknown dashboard action")
	}
}

func (h *UpdateHandler) dashboardGroup(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, id common.ChatID, action string) error {
	var group *chat.Settings
	var err error
	if id.Value == 0 {
		group, err = h.firstPlayerGroup(ctx, user)
	} else {
		group, err = h.readableGroup(ctx, id, user)
	}
	if err != nil {
		return err
	}
	if group == nil {
		return h.unavailableGroup(ctx, target, locale)
	}
	settings := *group
	settings.Locale = locale
	ctx = withCallbackScope(ctx, chatScope(group.ChatID))
	switch action {
	case "matches":
		return h.upcoming(ctx, target, settings)
	case "events":
		return h.subscribedEvents(ctx, target, settings, false)
	default:
		return h.dashboardRanking(ctx, target, settings, user, false)
	}
}

func (h *UpdateHandler) dashboardProfile(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, id common.ChatID) error {
	title := bold(h.Texts.Get("dashboard.profile", locale))
	bets, form := betsFilterCallback("", nil, "", 0), "me:insights"
	if id.Value != 0 {
		group, err := h.readableGroup(ctx, id, user)
		if err != nil {
			return err
		}
		if group == nil {
			return h.unavailableGroup(ctx, target, locale)
		}
		ctx = withCallbackScope(ctx, callbackScope{origin: id.Value})
		title += "\n" + escapeHTML(truncate(group.Title, 50))
		bets = betsFilterCallback("", &id, "", 0)
		form = insightsFilterCallback("", &id)
	}
	entry := func(key, data string) InlineButton { return button(h.Texts.Get(key, locale), data) }
	rows := [][]InlineButton{
		{entry("private.results", ternary(id.Value != 0, "me:here", "me:results")), entry("private.chats", "me:chats:0")},
		{entry("private.bets", bets), entry("private.achievements", "me:achievements")},
		{entry("insights.title", form)},
	}
	if _, ok := h.Chats.(subscription.FavoriteRepository); ok {
		rows[2] = append(rows[2], entry("favorites.title", favoriteListRoute("p", id, 0)))
	}
	if id.Value != 0 {
		origin := "p"
		if row := h.competitionsRow(locale, origin, id); len(row) > 0 {
			rows = append(rows, row)
		}
		if _, ok := h.Scoring.(scoring.PlayerProgressReader); ok {
			rows = append(rows, []InlineButton{entry("records.title", seasonRoute(origin, "records", id, 0))})
		}
	}
	if h.Odds != nil {
		rows = append(rows, []InlineButton{entry("odds.contests", contestRoute(id, 0))})
	}
	rows = append(rows, []InlineButton{h.backButton(locale, dashboardRoute("home", id))})
	return h.respond(ctx, target, title, &InlineKeyboard{InlineKeyboard: rows})
}
