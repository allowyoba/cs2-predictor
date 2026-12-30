package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type duelPanel struct {
	*UpdateHandler
	repo    scoring.DuelRepository
	target  replyTarget
	user    common.UserID
	locale  common.LocaleCode
	origin  string
	history int
}

func isDuelRoute(data string) bool {
	return strings.HasPrefix(data, "vs:") || strings.HasPrefix(data, "duel:accept:") || strings.HasPrefix(data, "duel:revoke:")
}

func (d *duelPanel) navigate(ctx context.Context, data string) error {
	route, trail, has := strings.Cut(data, "!")
	if !isDuelRoute(route) || len(data) > callbackDataLimit {
		return scoring.ErrDuelUnavailable
	}
	if has {
		origin, n, ok := strings.Cut(trail, ".")
		page, err := strconv.ParseUint(n, 36, 16)
		if !ok || err != nil || page > 10000 || (origin != "p" && !validDayOrigin(origin, -1)) {
			return scoring.ErrDuelUnavailable
		}
		d.origin, d.history = origin, int(page)
	}
	_, payload, _ := strings.Cut(route, ":")
	return d.route(ctx, strings.Split(payload, ":"))
}

func (d duelPanel) trail() string {
	return "!" + d.origin + "." + strconv.FormatInt(int64(d.history), 36)
}

func (h *UpdateHandler) duelScreen(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, data string) error {
	if target.chatID.Value != user.Value || user.Value <= 0 {
		return chat.ErrAccessDenied
	}
	ctx = withCallbackScope(ctx, callbackScope{})
	repo, ok := h.Scoring.(scoring.DuelRepository)
	if !ok || h.Authorization == nil {
		return h.refuse(ctx, target, locale, "d:home")
	}
	d := duelPanel{UpdateHandler: h, repo: repo, target: target, user: user, locale: locale, origin: "p"}
	err := d.navigate(ctx, data)
	if errors.Is(err, scoring.ErrDuelUnavailable) || errors.Is(err, chat.ErrAccessDenied) {
		if errors.Is(err, chat.ErrAccessDenied) {
			common.DenyNavigation(ctx)
		} else {
			common.InvalidateNavigation(ctx)
		}
		return d.show(ctx, d.txt("unavailable"), [][]InlineButton{{button(d.txt("title"), "vs:home"), h.backButton(locale, "d:home")}})
	}
	return err
}

func (d duelPanel) txt(key string, args ...any) string {
	name := "duel." + key
	return d.Texts.Get(name, d.locale, args...)
}
func (d duelPanel) show(ctx context.Context, text string, rows [][]InlineButton) error {
	for _, row := range rows {
		for i := range row {
			cb := row[i].CallbackData
			if cb != nil && isDuelRoute(*cb) {
				*cb += d.trail()
			}
		}
	}
	return d.respond(ctx, d.target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func playerGroupKey(id common.ChatID) string { return strconv.FormatInt(id.Value, 36) }
func duelHome(id common.ChatID, page int) string {
	return fmt.Sprintf("vs:home:%s:%d", playerGroupKey(id), page)
}

func (d duelPanel) route(ctx context.Context, a []string) error {
	if len(a) == 1 && a[0] == "home" {
		return d.home(ctx)
	}
	if len(a) < 2 {
		return scoring.ErrDuelUnavailable
	}
	switch a[0] {
	case "view", "accept", "revoke":
		return d.open(ctx, a)
	}
	id, err := strconv.ParseInt(a[1], 36, 64)
	if err != nil || id >= 0 {
		return scoring.ErrDuelUnavailable
	}
	group, err := d.readableGroup(ctx, common.ChatID{Value: id}, d.user)
	if err != nil {
		return err
	}
	if group == nil {
		return chat.ErrAccessDenied
	}
	if a[0] == "home" && len(a) == 3 {
		page, err := duelPage(a[2])
		if err != nil {
			return err
		}
		return d.list(ctx, *group, page)
	}
	return d.setup(ctx, *group, a)
}

func duelPage(value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 || n > 10000 {
		return 0, scoring.ErrDuelUnavailable
	}
	return n, nil
}

func (d duelPanel) open(ctx context.Context, a []string) error {
	id, page, err := parseDuelTarget(a)
	if err != nil {
		return err
	}
	seat, err := d.repo.DuelSeat(ctx, id, d.user, d.Clock.Now())
	if err != nil {
		return err
	}
	group, err := d.readableGroup(ctx, seat.Chat, d.user)
	if err != nil {
		return err
	}
	if group == nil {
		return chat.ErrAccessDenied
	}
	if a[0] == "revoke" {
		if err := d.repo.RevokeDuel(ctx, id, d.user); err != nil {
			return err
		}
		return d.list(ctx, *group, d.history)
	}
	if seat.Guest.Value == 0 && seat.Host != d.user {
		if err := guardGroupMember(d.UpdateHandler, ctx, seat.Chat, seat.Host); err != nil {
			return err
		}
	}
	if a[0] == "accept" {
		if err := d.repo.AcceptDuel(ctx, id, d.user, d.Clock.Now()); err != nil {
			return err
		}
	}
	return d.detail(ctx, *group, id, page)
}

func (d duelPanel) list(ctx context.Context, group chat.Settings, page int) error {
	d.history = page
	items, err := d.repo.Duels(ctx, group.ChatID, d.user, d.Clock.Now(), page)
	if err != nil {
		return err
	}
	if page > 0 && len(items) == 0 {
		return d.list(ctx, group, 0)
	}
	title := bold(d.txt("title")) + " · " + escapeHTML(truncate(group.Title, 50)) + "\n" + d.txt("intro")
	key := playerGroupKey(group.ChatID)
	rows := [][]InlineButton{
		{button(d.txt("day"), "vs:day:"+key), button(d.txt("event"), "vs:event:"+key)},
		{button(d.txt("picks"), "vs:picks:"+key)},
	}
	if len(items) > 0 {
		title += "\n\n" + bold(d.txt("history"))
	}
	for _, item := range items[:min(len(items), scoring.DuelHistoryPage)] {
		opponent := d.txt("invited")
		if item.Guest.Value != 0 {
			host, guest := d.names(item)
			opponent = guest
			if d.user == item.Guest {
				opponent = host
			}
		}
		label := item.Created.In(chat.ZoneOrDefault(item.Zone)).Format("02.01") + " · " + truncate(opponent, 18) + " · " + truncate(d.label(item), 20)
		rows = append(rows, []InlineButton{button(label, "vs:view:"+item.ID.String())})
	}
	rows = d.pagination(rows, page, len(items) > scoring.DuelHistoryPage, func(n int) string { return duelHome(group.ChatID, n) })
	rows = append(rows, []InlineButton{d.backButton(d.locale, playerParent(d.origin, group.ChatID))})
	return d.show(ctx, title, rows)
}

func (d duelPanel) pagination(rows [][]InlineButton, page int, more bool, cb func(int) string) [][]InlineButton {
	nav := []InlineButton{}
	if page > 0 {
		nav = append(nav, button(d.Texts.Get("day.previous", d.locale), cb(page-1)))
	}
	if more {
		nav = append(nav, button(d.txt("next"), cb(page+1)))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	return rows
}

func (d duelPanel) home(ctx context.Context) error {
	group, err := d.firstPlayerGroup(ctx, d.user)
	if err != nil {
		return err
	}
	if group == nil {
		return d.show(ctx, d.Texts.Get("day.unavailable", d.locale), [][]InlineButton{{d.backButton(d.locale, "d:home")}})
	}
	return d.list(ctx, *group, 0)
}

func parseDuelTarget(a []string) (common.RequestID, int, error) {
	if len(a) < 2 || len(a) > 3 || len(a[1]) != 32 {
		return common.RequestID{}, 0, scoring.ErrDuelUnavailable
	}
	id, err := common.ParseRequestID(a[1])
	if err != nil {
		return common.RequestID{}, 0, scoring.ErrDuelUnavailable
	}
	if len(a) == 3 {
		page, err := duelPage(a[2])
		return id, page, err
	}
	return id, 0, nil
}
