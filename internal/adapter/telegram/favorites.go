package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

type favoritesView struct {
	origin string
	page   int
	user   common.UserID
	locale common.LocaleCode
	target replyTarget
	store  subscription.FavoriteRepository
	group  chat.Settings
}

func favoriteListRoute(origin string, id common.ChatID, page int) string {
	return "fav:list:" + origin + ":" + playerGroupKey(id) + ":" + strconv.FormatInt(int64(page), 36)
}

func (v favoritesView) route(action, arg string) string {
	return "fav:" + action + ":" + v.origin + ":" + playerGroupKey(v.group.ChatID) + ":" + strconv.FormatInt(int64(v.page), 36) + ":" + arg
}

func (v favoritesView) list(page int) string {
	return favoriteListRoute(v.origin, v.group.ChatID, page)
}

func (v favoritesView) parent() string {
	return playerParent(v.origin, v.group.ChatID)
}

func playerParent(origin string, id common.ChatID) string {
	switch origin {
	case "p":
		return dashboardRoute("profile", id)
	case "n":
		return callbackScope{origin: id.Value}.prefix() + "prefs:home"
	case "m":
		return dashboardRoute("home", id)
	default:
		page, _ := strconv.ParseInt(origin[1:], 36, 32)
		return playerCallback(id, int(page))
	}
}

func validFavoriteOrigin(origin string, id int64) bool {
	if origin == "p" || origin == "m" || origin == "n" {
		return true
	}
	return validDayOrigin(origin, id)
}

func validDayOrigin(origin string, id int64) bool {
	if !strings.HasPrefix(origin, "d") || id >= 0 {
		return false
	}
	page, err := strconv.ParseUint(origin[1:], 36, 32)
	return err == nil && page <= 1000 && origin == "d"+strconv.FormatUint(page, 36)
}

func (v *favoritesView) parseRoute(data string) ([]string, int64, error) {
	args := strings.Split(data, ":")
	if len(args) < 5 || args[0] != "fav" || len(data) > callbackDataLimit {
		return nil, 0, newValidationError("invalid favorites route")
	}
	id, err := strconv.ParseInt(args[3], 36, 64)
	if err != nil || id > 0 || !validFavoriteOrigin(args[2], id) {
		return nil, 0, newValidationError("invalid favorites group")
	}
	page, err := strconv.ParseUint(args[4], 36, 32)
	if err != nil || page > 10000 {
		return nil, 0, newValidationError("invalid team page")
	}
	v.origin, v.page = args[2], int(page)
	return args, id, nil
}

func (h *UpdateHandler) favoritesScreen(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, data, query string) error {
	if target.chatID.Value != user.Value || user.Value <= 0 {
		return chat.ErrAccessDenied
	}
	ctx = withCallbackScope(ctx, callbackScope{})
	store, ok := h.Chats.(subscription.FavoriteRepository)
	if !ok {
		return h.refuse(ctx, target, locale, "d:home")
	}
	v := favoritesView{target: target, user: user, locale: locale, store: store}
	if data == "fav:start" {
		group, err := h.firstPlayerGroup(ctx, user)
		if err != nil {
			return err
		}
		if group != nil {
			v.group = *group
		}
		v.origin = "p"
		return h.favoriteList(ctx, v, query)
	}
	args, id, err := v.parseRoute(data)
	if err != nil {
		return err
	}
	if id < 0 {
		group, err := h.readableGroup(ctx, common.ChatID{Value: id}, user)
		if err != nil {
			return err
		}
		if group == nil {
			common.DenyNavigation(ctx)
			return h.respond(ctx, target, h.Texts.Get("callback.group_unavailable", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{{button(h.Texts.Get("favorites.title", locale), favoriteListRoute("p", common.ChatID{}, 0))}}})
		}
		v.group = *group
	}
	if args[1] == "list" && len(args) == 5 {
		return h.favoriteList(ctx, v, query)
	}
	if len(args) != 6 || query != "" {
		return newValidationError("invalid favorites action")
	}
	return h.favoriteAction(ctx, v, args[1], args[5])
}

func (h *UpdateHandler) favoriteAction(ctx context.Context, v favoritesView, action, arg string) error {
	switch action {
	case "mode":
		mode := subscription.ReminderMode(arg)
		if mode != subscription.RemindersAll && mode != subscription.RemindersFavorites && mode != subscription.RemindersOff {
			return newValidationError("invalid reminder mode")
		}
		current, err := v.store.ReminderMode(ctx, v.user)
		if err != nil {
			return err
		}
		if current == mode {
			return h.favoriteList(ctx, v, "")
		}
		if err := v.store.SetReminderMode(ctx, v.user, mode); err != nil {
			return err
		}
		return h.favoriteList(ctx, v, "")
	case "open", "save", "drop":
		parsed, err := uuid.Parse(arg)
		if err != nil {
			return newValidationError("invalid team id")
		}
		return h.favoriteDetail(ctx, v, common.TeamID{Value: parsed}, action)
	default:
		return newValidationError("invalid team action")
	}
}

func (h *UpdateHandler) favoriteList(ctx context.Context, v favoritesView, query string) error {
	title := bold(h.Texts.Get("favorites.title", v.locale))
	if v.group.ChatID.Value < 0 {
		title += " · " + escapeHTML(truncate(v.group.Title, 36))
	}
	lines := []string{title, h.Texts.Get("favorites.help", v.locale)}
	var rows [][]InlineButton
	if query != "" {
		return h.searchFavorites(ctx, v, lines, query)
	}
	items, more, err := v.store.TeamList(ctx, v.user, v.group.ChatID, v.page)
	if err != nil {
		return err
	}
	if v.page > 0 && len(items) == 0 {
		v.page = 0
		return h.favoriteList(ctx, v, "")
	}
	for _, item := range items {
		label := item.Game + " · " + truncate(item.Name, 34)
		if item.Saved {
			label = "★ " + label
		}
		if item.Subscribed {
			label = "✓ " + label
		}
		rows = append(rows, []InlineButton{button(label, v.route("open", compactUUID(item.Team.Value)))})
	}
	if len(items) == 0 {
		lines = append(lines, h.Texts.Get("favorites.empty", v.locale))
	}
	rows = append(rows, favoritePages(v, v.page, more)...)
	mode, err := v.store.ReminderMode(ctx, v.user)
	if err != nil {
		return err
	}
	lines = append(lines, "", h.Texts.Get("favorites.reminders", v.locale))
	rows = append(rows, h.reminderChoices(v, mode)...)
	back := v.parent()
	rows = append(rows, []InlineButton{h.backButton(v.locale, back)})
	return h.respond(ctx, v.target, strings.Join(lines, "\n"), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) searchFavorites(ctx context.Context, v favoritesView, lines []string, query string) error {
	var rows [][]InlineButton
	if h.Catalog == nil {
		return h.refuse(ctx, v.target, v.locale, v.list(v.page))
	}
	teams, err := h.Catalog.SearchTeams(ctx, truncate(query, 64), 12, competition.Games)
	if err != nil {
		return err
	}
	for _, team := range teams {
		rows = append(rows, []InlineButton{button(truncate(team.Name, 42), v.route("open", compactUUID(team.ID.Value)))})
	}
	if len(rows) == 0 {
		lines = append(lines, h.Texts.Get("favorites.empty", v.locale))
	}
	rows = append(rows, []InlineButton{h.backButton(v.locale, v.list(v.page))})
	return h.respond(ctx, v.target, strings.Join(lines, "\n"), &InlineKeyboard{InlineKeyboard: rows})
}

func favoritePages(v favoritesView, page int, more bool) [][]InlineButton {
	if !more && page == 0 {
		return nil
	}
	var nav []InlineButton
	if page > 0 {
		nav = append(nav, button("‹ "+strconv.Itoa(page), v.list(page-1)))
	}
	if more {
		nav = append(nav, button(strconv.Itoa(page+2)+" ›", v.list(page+1)))
	}
	return [][]InlineButton{nav}
}

func (h *UpdateHandler) reminderChoices(v favoritesView, selected subscription.ReminderMode) [][]InlineButton {
	var rows [][]InlineButton
	for _, mode := range []subscription.ReminderMode{subscription.RemindersFavorites, subscription.RemindersAll, subscription.RemindersOff} {
		key := "favorites." + string(mode)
		mark := "○ "
		if mode == selected {
			mark = "✓ "
		}
		rows = append(rows, []InlineButton{button(mark+h.Texts.Get(key, v.locale), v.route("mode", string(mode)))})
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
		return h.favoriteList(ctx, v, "")
	}
	if action != "open" && item.Saved != (action == "save") {
		item.Saved = action == "save"
		if err := v.store.SaveFavorite(ctx, v.user, team, item.Saved); err != nil {
			return err
		}
	}
	lines := []string{bold(escapeHTML(truncate(item.Name, 50))) + " · " + escapeHTML(item.Game)}
	key, verb := "favorites.add", "save"
	if item.Saved {
		key, verb = "favorites.remove", "drop"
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
			form.Leaders = form.Leaders[:min(5, len(form.Leaders))]
			lines = append(lines, h.teamFormText(v.locale, form))
			ctx = h.leaderboardCard(ctx, id, v.locale, item.Name, form.Leaders)
		}
		if row := h.favoriteGroupControls(ctx, v, team, item.Subscribed); len(row) > 0 {
			rows = append(rows, row)
		}
	}
	rows = append(rows, []InlineButton{h.backButton(v.locale, v.list(v.page))})
	text := strings.Join(lines, "\n")
	return h.respond(ctx, v.target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) favoriteGroupControls(ctx context.Context, v favoritesView, team common.TeamID, subscribed bool) []InlineButton {
	if h.Targets == nil || h.Authorization == nil {
		return nil
	}
	id := v.group.ChatID
	manager, err := h.Authorization.HasPermission(ctx, id, v.user, chat.PermissionManageMatches)
	if err != nil || !manager {
		return nil
	}
	route, label := cbTargetSubscribe(team), "favorites.group_add"
	if subscribed {
		route, label = (followSelection{kind: subscription.TargetTeam, id: team.Value}).route("i"), "favorites.group_manage"
	}
	return []InlineButton{button(h.Texts.Get(label, v.locale, truncate(v.group.Title, 22)), chatScope(id).prefix()+route)}
}

func (h *UpdateHandler) teamFormText(locale common.LocaleCode, r scoring.TeamForm) string {
	lines := []string{h.Texts.Get("favorites.table", locale)}
	listed := false
	for _, leader := range r.Leaders {
		if leader.UserID == r.Mine.UserID {
			listed = true
		}
	}
	if r.Mine.Predictions > 0 && !listed {
		p := r.Mine
		lines = append(lines, h.Texts.Get("favorites.mine", locale, p.Rank, p.Points, p.AccuracyPercent(), p.CorrectPredictions, p.Predictions))
	} else if r.Mine.Predictions == 0 {
		lines = append(lines, h.Texts.Get("favorites.no_picks", locale))
	}
	for _, p := range r.Leaders {
		lines = append(lines, fmt.Sprintf("%d. %s · %d · %d%% (%d/%d)", p.Rank, escapeHTML(truncate(p.DisplayName, 20)), p.Points, p.AccuracyPercent(), p.CorrectPredictions, p.Predictions))
	}
	return strings.Join(lines, "\n")
}
