package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
)

type favoritesView struct {
	user   common.UserID
	locale common.LocaleCode
	target replyTarget
	store  subscription.FavoriteRepository
	group  chat.Settings
}

func favoriteRoute(action string, id common.ChatID, arg string) string {
	return "team:" + action + ":" + playerGroupKey(id) + ":" + arg
}

func (v favoritesView) route(action, arg string) string {
	return favoriteRoute(action, v.group.ChatID, arg)
}

func (h *UpdateHandler) favoritesScreen(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, data, query string) error {
	if target.chatID.Value != user.Value || user.Value <= 0 {
		return chat.ErrAccessDenied
	}
	ctx = withCallbackScope(ctx, callbackScope{})
	store, ok := h.Chats.(subscription.FavoriteRepository)
	if !ok {
		return h.refuse(ctx, target, locale, "pstats:menu")
	}
	v := favoritesView{target: target, user: user, locale: locale, store: store}
	args := strings.Split(data, ":")
	if len(args) == 2 && args[1] == "home" {
		group, err := h.firstPlayerGroup(ctx, user)
		if err != nil {
			return err
		}
		if group != nil {
			v.group = *group
		}
		return h.favoriteList(ctx, v, 0, query)
	}
	if len(args) != 4 {
		return newValidationError("invalid team route")
	}
	id, err := strconv.ParseInt(args[2], 36, 64)
	if err != nil || id > 0 {
		return newValidationError("invalid group")
	}
	if id < 0 {
		group, err := h.readableGroup(ctx, common.ChatID{Value: id}, user)
		if err != nil {
			return err
		}
		if group == nil {
			common.DenyNavigation(ctx)
			return h.respond(ctx, target, h.Texts.Get("callback.group_unavailable", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{{button(h.Texts.Get("favorites.title", locale), favoriteRoute("home", common.ChatID{}, "0"))}}})
		}
		v.group = *group
	}
	return h.favoriteAction(ctx, v, args[1], args[3], query)
}

func (h *UpdateHandler) favoriteAction(ctx context.Context, v favoritesView, action, arg, query string) error {
	switch action {
	case "home":
		page, err := strconv.Atoi(arg)
		if err != nil || page < 0 || page > 10000 {
			return newValidationError("invalid team page")
		}
		return h.favoriteList(ctx, v, page, query)
	case "remind":
		mode := subscription.ReminderMode(arg)
		if mode != subscription.RemindersAll && mode != subscription.RemindersFavorites && mode != subscription.RemindersOff {
			return newValidationError("invalid reminder mode")
		}
		if err := v.store.SetReminderMode(ctx, v.user, mode); err != nil {
			return err
		}
		return h.favoriteList(ctx, v, 0, "")
	case "info", "add", "remove":
		parsed, err := uuid.Parse(arg)
		if err != nil {
			return newValidationError("invalid team id")
		}
		return h.favoriteDetail(ctx, v, common.TeamID{Value: parsed}, action)
	default:
		return newValidationError("invalid team action")
	}
}

func (h *UpdateHandler) favoriteList(ctx context.Context, v favoritesView, page int, query string) error {
	title := bold(h.Texts.Get("favorites.title", v.locale))
	if v.group.ChatID.Value < 0 {
		title += " · " + escapeHTML(truncate(v.group.Title, 36))
	}
	lines := []string{title, h.Texts.Get("favorites.help", v.locale)}
	var rows [][]InlineButton
	if query != "" {
		return h.searchFavorites(ctx, v, lines, query)
	}
	items, more, err := v.store.TeamList(ctx, v.user, v.group.ChatID, page)
	if err != nil {
		return err
	}
	if page > 0 && len(items) == 0 {
		return h.favoriteList(ctx, v, 0, "")
	}
	for _, item := range items {
		label := item.Game + " · " + truncate(item.Name, 34)
		if item.Saved {
			label = "★ " + label
		}
		if item.Subscribed {
			label = "✓ " + label
		}
		rows = append(rows, []InlineButton{button(label, v.route("info", compactUUID(item.Team.Value)))})
	}
	if len(items) == 0 {
		lines = append(lines, h.Texts.Get("favorites.empty", v.locale))
	}
	rows = append(rows, favoritePages(v, page, more)...)
	mode, err := v.store.ReminderMode(ctx, v.user)
	if err != nil {
		return err
	}
	lines = append(lines, "", h.Texts.Get("favorites.reminders", v.locale))
	rows = append(rows, h.reminderChoices(v, mode)...)
	back := "pstats:menu"
	if v.group.ChatID.Value < 0 {
		back = playerCallback(v.group.ChatID, 0)
	}
	rows = append(rows, []InlineButton{h.backButton(v.locale, back)})
	return h.respond(ctx, v.target, strings.Join(lines, "\n"), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) searchFavorites(ctx context.Context, v favoritesView, lines []string, query string) error {
	var rows [][]InlineButton
	if h.Catalog == nil {
		return h.refuse(ctx, v.target, v.locale, v.route("home", "0"))
	}
	teams, err := h.Catalog.SearchTeams(ctx, truncate(query, 64), 12, competition.Games)
	if err != nil {
		return err
	}
	for _, team := range teams {
		rows = append(rows, []InlineButton{button(truncate(team.Name, 42), v.route("info", compactUUID(team.ID.Value)))})
	}
	if len(rows) == 0 {
		lines = append(lines, h.Texts.Get("favorites.empty", v.locale))
	}
	rows = append(rows, []InlineButton{h.backButton(v.locale, v.route("home", "0"))})
	return h.respond(ctx, v.target, strings.Join(lines, "\n"), &InlineKeyboard{InlineKeyboard: rows})
}

func favoritePages(v favoritesView, page int, more bool) [][]InlineButton {
	if !more && page == 0 {
		return nil
	}
	var nav []InlineButton
	if page > 0 {
		nav = append(nav, button("‹ "+strconv.Itoa(page), v.route("home", strconv.Itoa(page-1))))
	}
	if more {
		nav = append(nav, button(strconv.Itoa(page+2)+" ›", v.route("home", strconv.Itoa(page+1))))
	}
	return [][]InlineButton{nav}
}

func (h *UpdateHandler) reminderChoices(v favoritesView, selected subscription.ReminderMode) [][]InlineButton {
	var rows [][]InlineButton
	for _, mode := range []subscription.ReminderMode{subscription.RemindersFavorites, subscription.RemindersAll, subscription.RemindersOff} {
		key := "favorites." + string(mode)
		mark := "○ "
		if mode == selected {
			mark = "● "
		}
		rows = append(rows, []InlineButton{button(mark+h.Texts.Get(key, v.locale), v.route("remind", string(mode)))})
	}
	return rows
}

func (h *UpdateHandler) favoriteDetail(ctx context.Context, v favoritesView, team common.TeamID, action string) error {
	id := v.group.ChatID
	item, err := v.store.TeamChoice(ctx, v.user, id, team)
	if err != nil {
		return err
	}
	if item == nil {
		return h.favoriteList(ctx, v, 0, "")
	}
	if action != "info" {
		item.Saved = action == "add"
		if err := v.store.SaveFavorite(ctx, v.user, team, item.Saved); err != nil {
			return err
		}
	}
	lines := []string{bold(escapeHTML(truncate(item.Name, 50))) + " · " + escapeHTML(item.Game)}
	key, verb := "favorites.add", "add"
	if item.Saved {
		key, verb = "favorites.remove", "remove"
		lines = append(lines, h.Texts.Get("favorites.saved", v.locale))
	}
	rows := [][]InlineButton{{button(h.Texts.Get(key, v.locale), v.route(verb, compactUUID(team.Value)))}}
	if id.Value < 0 {
		state := "favorites.unsubscribed"
		if item.Subscribed {
			state = "favorites.subscribed"
		}
		lines = append(lines, "", bold(escapeHTML(truncate(v.group.Title, 36))), h.Texts.Get(state, v.locale))
		if reader, ok := h.Scoring.(scoring.TeamFormReader); ok {
			form, err := reader.TeamForm(ctx, id, v.user, team, h.Clock.Now())
			if err != nil {
				return err
			}
			lines = append(lines, h.teamFormText(v.locale, form))
			ctx = h.leaderboardCard(ctx, id, v.locale, item.Name, form.Leaders)
		}
		if h.Targets != nil && h.Authorization != nil {
			if manager, err := h.Authorization.HasPermission(ctx, id, v.user, chat.PermissionManageMatches); err == nil && manager {
				route := cbTargetSubscribe(team)
				label := "favorites.group_add"
				if item.Subscribed {
					route = "targets:mine"
					label = "favorites.group_manage"
				}
				rows = append(rows, []InlineButton{button(h.Texts.Get(label, v.locale, truncate(v.group.Title, 22)), chatScope(id).prefix()+route)})
			}
		}
	}
	rows = append(rows, []InlineButton{h.backButton(v.locale, v.route("home", "0"))})
	text := strings.Join(lines, "\n")
	return h.respond(ctx, v.target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) teamFormText(locale common.LocaleCode, r scoring.TeamForm) string {
	lines := []string{h.Texts.Get("favorites.table", locale)}
	if r.Mine.Predictions > 0 {
		p := r.Mine
		lines = append(lines, h.Texts.Get("favorites.mine", locale, p.Rank, p.Points, p.AccuracyPercent(), p.CorrectPredictions, p.Predictions))
	} else {
		lines = append(lines, h.Texts.Get("favorites.no_picks", locale))
	}
	for _, p := range r.Leaders {
		lines = append(lines, fmt.Sprintf("%d. %s · %d · %d%% (%d/%d)", p.Rank, escapeHTML(truncate(p.DisplayName, 20)), p.Points, p.AccuracyPercent(), p.CorrectPredictions, p.Predictions))
	}
	return strings.Join(lines, "\n")
}
