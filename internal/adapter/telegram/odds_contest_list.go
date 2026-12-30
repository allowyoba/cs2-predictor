package telegram

import (
	"context"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func contestRoute(id common.ChatID, page int) string {
	return "lines:" + playerGroupKey(id) + ":" + strconv.Itoa(page)
}

func contestBack(parts []string, id common.ChatID, private bool) string {
	if len(parts) != 4 || len(parts[3]) < 2 {
		return "g:stats"
	}
	page, err := strconv.ParseUint(parts[3][1:], 36, 16)
	if err != nil {
		return "g:stats"
	}
	switch parts[3][0] {
	case 'g':
		return "rank:open:" + strconv.Itoa(int(page))
	case 'p':
		if private {
			return contestRoute(id, int(page))
		}
	case 'a':
		if private {
			return contestRoute(common.ChatID{}, int(page))
		}
	}
	return "g:stats"
}

type contestList struct {
	id     common.ChatID
	title  string
	locale common.LocaleCode
	zone   *time.Location
	origin string
	page   int
}

func (l contestList) route(n int) string {
	if l.origin == "g" {
		return "rank:open:" + strconv.Itoa(n)
	}
	return contestRoute(l.id, n)
}

func (h *UpdateHandler) oddsContests(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, raw string) (bool, error) {
	page, err := strconv.ParseUint(raw, 10, 16)
	if err != nil {
		return false, newValidationError("invalid contest page")
	}
	user := common.UserID{Value: cb.From.ID}
	if h.Authorization == nil {
		return false, chat.ErrAccessDenied
	}
	member, err := h.Authorization.IsMember(ctx, s.ChatID, user)
	if err != nil {
		return false, err
	}
	if !member {
		return false, chat.ErrAccessDenied
	}
	l := contestList{s.ChatID, managedScreenContext(target, s, h.Texts.Get("odds.contests", s.Locale)), s.Locale, chatZone(s), "g", int(page)}
	return false, h.showContests(ctx, target, user, l)
}

func (h *UpdateHandler) personalOddsContests(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, data string) error {
	key, raw, ok := strings.Cut(data, ":")
	id, e := strconv.ParseInt(key, 36, 64)
	page, err := strconv.ParseUint(raw, 10, 16)
	if !ok || e != nil || id > 0 || err != nil {
		return newValidationError("invalid contest route")
	}
	if h.Authorization == nil || target.chatID.Value != user.Value {
		return chat.ErrAccessDenied
	}
	l := contestList{common.ChatID{Value: id}, h.Texts.Get("odds.contests", locale), locale, h.userZone(ctx, user), "a", int(page)}
	if id < 0 {
		group, err := h.readableGroup(ctx, l.id, user)
		if err != nil {
			return err
		}
		if group == nil {
			return h.unavailableGroup(ctx, target, locale)
		}
		l.origin = "p"
		l.title += " · " + escapeHTML(truncate(group.Title, 36))
	}
	return h.showContests(withCallbackScope(ctx, callbackScope{}), target, user, l)
}

func (h *UpdateHandler) contestPolls(ctx context.Context, user common.UserID, id common.ChatID) ([]prediction.Poll, map[common.ChatID]string, error) {
	if id.Value < 0 {
		store, ok := h.Odds.(interface {
			ActiveOddsContests(context.Context, common.ChatID) ([]prediction.Poll, error)
		})
		if !ok {
			return nil, nil, chat.ErrAccessDenied
		}
		polls, err := store.ActiveOddsContests(ctx, id)
		return polls, map[common.ChatID]string{id: ""}, err
	}
	store, ok := h.Odds.(interface {
		ActiveOddsContestsAll(context.Context) ([]prediction.Poll, error)
	})
	if !ok {
		return nil, nil, chat.ErrAccessDenied
	}
	polls, err := store.ActiveOddsContestsAll(ctx)
	if err != nil {
		return nil, nil, err
	}
	titles, err := h.oddsMemberChats(ctx, polls, user)
	return polls, titles, err
}

func (h *UpdateHandler) showContests(ctx context.Context, target replyTarget, user common.UserID, l contestList) error {
	polls, titles, err := h.contestPolls(ctx, user, l.id)
	if err != nil {
		return err
	}
	type choice struct{ label, action string }
	var items []choice
	matches := map[common.MatchID]*competition.Match{}
	now := h.Clock.Now()
	for _, p := range polls {
		title, ok := titles[p.ChatID]
		if !ok || !oddsContestOpen(&p, p.ChatID, now) {
			continue
		}
		m, loaded := matches[p.MatchID]
		if !loaded {
			m, err = h.Catalog.FindMatch(ctx, p.MatchID)
			if err != nil {
				return err
			}
			matches[p.MatchID] = m
		}
		if !prediction.OddsPollMatches(p, m, now) {
			continue
		}
		label := p.ClosesAt.In(l.zone).Format("02.01 15:04") + " · " + truncate(m.FirstTeam.Name, 14) + " — " + truncate(m.SecondTeam.Name, 14)
		if title != "" {
			label += " · " + truncate(title, 14)
		}
		action := "odds:play:" + strings.ReplaceAll(p.ID.Value.String(), "-", "")
		if l.origin != "g" {
			action = chatScope(p.ChatID).prefix() + action
		}
		items = append(items, choice{label, action})
	}
	const size = 8
	pages := (len(items) + size - 1) / size
	page := min(l.page, max(pages-1, 0))
	rows := [][]InlineButton{}
	for _, item := range items[page*size : min(len(items), (page+1)*size)] {
		rows = append(rows, []InlineButton{button(item.label, item.action+":"+l.origin+strconv.FormatInt(int64(page), 36))})
	}
	if nav := paginationRow(page, pages, h.Texts.Get("stats.page", l.locale, page+1, pages), l.route); nav != nil {
		rows = append(rows, nav)
	}
	text := l.title + " · " + escapeHTML(l.zone.String())
	if len(items) == 0 {
		text += "\n\n" + h.Texts.Get("stats.empty", l.locale)
	}
	back := dashboardRoute("profile", l.id)
	if l.origin == "g" {
		back = "g:stats"
	}
	rows = append(rows, []InlineButton{h.backButton(l.locale, back)})
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}
