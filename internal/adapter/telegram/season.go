package telegram

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func (h *UpdateHandler) firstPlayerGroup(ctx context.Context, user common.UserID) (*chat.Settings, error) {
	reader, ok := h.Scoring.(scoring.PlayerDayReader)
	if !ok {
		return nil, nil
	}
	groups, err := reader.PlayerGroups(ctx, user, h.Clock.Now())
	if err != nil {
		return nil, err
	}
	return h.playerGroup(ctx, user, playerCandidates(groups, common.ChatID{}, false))
}

func seasonRoute(origin, kind string, id common.ChatID, page int) string {
	return fmt.Sprintf("cup:%s:%s:%d:%s", kind, playerGroupKey(id), page, origin)
}

func (h *UpdateHandler) competitionsRow(locale common.LocaleCode, origin string, id common.ChatID) []InlineButton {
	var row []InlineButton
	if _, ok := h.Scoring.(scoring.DuelRepository); ok {
		row = append(row, button(h.Texts.Get("duel.title", locale), duelHome(id, 0)+"!"+origin+".0"))
	}
	if _, ok := h.Scoring.(scoring.LeagueReader); ok {
		row = append(row, button(h.Texts.Get("league.title", locale), seasonRoute(origin, "month", id, 0)), button(h.Texts.Get("week.title", locale), seasonRoute(origin, "week", id, 0)))
	}
	return row
}

func (h *UpdateHandler) seasonGroup(ctx context.Context, user common.UserID, args []string) (*chat.Settings, int, error) {
	if len(args) == 2 {
		c, err := h.firstPlayerGroup(ctx, user)
		return c, 0, err
	}
	if len(args) != 5 {
		return nil, 0, newValidationError("invalid season route")
	}
	id, err := strconv.ParseInt(args[2], 36, 64)
	page, parseErr := strconv.Atoi(args[3])
	if err != nil || parseErr != nil || id >= 0 || page < 0 || page > 5200 || (args[4] != "p" && !validDayOrigin(args[4], id)) {
		return nil, 0, newValidationError("invalid season page")
	}
	c, err := h.readableGroup(ctx, common.ChatID{Value: id}, user)
	return c, page, err
}

type seasonView struct {
	text    string
	scene   matchcard.Scene
	offset  int
	earlier bool
}

func (h *UpdateHandler) seasonScreen(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, data string) error {
	if target.chatID.Value != user.Value || user.Value <= 0 {
		return chat.ErrAccessDenied
	}
	ctx = withCallbackScope(ctx, callbackScope{})
	args := strings.Split(data, ":")
	if len(args) < 2 || args[0] != "cup" || h.Authorization == nil {
		return h.refuse(ctx, target, locale, "d:home")
	}
	group, offset, err := h.seasonGroup(ctx, user, args)
	if err != nil {
		if navigationResult(nil, err) == "invalid" {
			common.InvalidateNavigation(ctx)
			return h.personalMenuNotice(ctx, target, locale, h.Texts.Get("callback.expired", locale))
		}
		return err
	}
	if group == nil {
		if len(args) == 5 {
			return h.unavailableGroup(ctx, target, locale)
		}
		return h.respond(ctx, target, h.Texts.Get("day.unavailable", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, "d:home")}}})
	}
	return h.showSeason(ctx, target, user, locale, group, args, offset)
}

func (h *UpdateHandler) showSeason(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, group *chat.Settings, args []string, offset int) error {
	if args[1] == "records" || args[1] == "share" {
		return h.recordsScreen(ctx, target, user, locale, group, args)
	}
	repo, ok := h.Scoring.(scoring.LeagueReader)
	if !ok {
		return h.refuse(ctx, target, locale, "d:home")
	}
	view, err := h.seasonReport(ctx, repo, group, user, locale, args[1], offset)
	if err != nil {
		return err
	}
	rows := h.seasonActions(locale, seasonOrigin(args), group.ChatID, args[1], view)
	if view.scene.Kind != "" && h.Cards != nil {
		ctx = withCard(richContext(ctx, []any{richParagraph(view.text)}), h.Cards, group.ChatID, view.scene)
	}
	return h.respond(ctx, target, view.text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) seasonReport(ctx context.Context, repo scoring.LeagueReader, group *chat.Settings, user common.UserID, locale common.LocaleCode, kind string, offset int) (seasonView, error) {
	var view seasonView
	switch kind {
	case "month":
		report, err := repo.League(ctx, group.ChatID, user, h.Clock.Now(), offset)
		if err != nil {
			return seasonView{}, err
		}
		view = h.leagueView(*group, locale, report)
	case "week":
		report, err := repo.Week(ctx, group.ChatID, user, h.Clock.Now(), offset)
		if err != nil {
			return seasonView{}, err
		}
		view = h.weekView(*group, locale, report, offset)
	default:
		return seasonView{}, newValidationError("unknown season section")
	}
	return view, nil
}

func seasonOrigin(args []string) string {
	if len(args) == 5 {
		return args[4]
	}
	return "p"
}

func (h *UpdateHandler) seasonActions(locale common.LocaleCode, origin string, id common.ChatID, kind string, v seasonView) [][]InlineButton {
	var nav []InlineButton
	if v.earlier {
		nav = append(nav, button(h.Texts.Get("season.older", locale), seasonRoute(origin, kind, id, v.offset+1)))
	}
	if v.offset > 0 {
		nav = append(nav, button(h.Texts.Get("season.newer", locale), seasonRoute(origin, kind, id, v.offset-1)))
	}
	var rows [][]InlineButton
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	return append(rows, h.competitionsRow(locale, origin, id), []InlineButton{h.backButton(locale, playerParent(origin, id))})
}

func (h *UpdateHandler) leagueView(group chat.Settings, locale common.LocaleCode, r scoring.LeagueTable) seasonView {
	level := func(l scoring.LeagueLevel) string {
		key := [...]string{"league.bronze", "league.silver", "league.gold"}[l]
		return h.Texts.Get(key, locale)
	}
	month := r.Month.Format("01.2006")
	own := r.Mine
	title := h.Texts.Get("league.title", locale) + " · " + month
	lines := []string{bold(title) + " · " + escapeHTML(truncate(group.Title, 36)),
		h.Texts.Get("league.summary", locale, r.Polls, r.Qualified, r.Participants),
		"", bold(level(own.Level))}
	if own.Place == 0 {
		lines = append(lines, h.Texts.Get("league.qualify", locale, own.Played, own.Required(), own.Available))
	} else if !slices.ContainsFunc(r.Leaders, func(p scoring.LeaguePlayer) bool { return p.User == own.User }) {
		lines = append(lines, h.Texts.Get("league.mine", locale, own.Place, own.Correct, own.Played, own.Rating()))
	}
	if r.Complete {
		lines = append(lines, h.Texts.Get("league.next", locale, level(own.Next)))
	}
	var scene matchcard.Scene
	if len(r.Leaders) > 0 {
		lines = append(lines, "", bold(h.Texts.Get("league.leaders", locale)))
		scene = rankingCard(h.Texts, locale, title, group.Title, false)
		scene.Detail = h.Texts.Get("league.leaders", locale)
		for _, p := range r.Leaders {
			lines = append(lines, fmt.Sprintf("%d. %s · %d%% · %d/%d", p.Place, escapeHTML(truncate(p.Name, 24)), p.Rating(), p.Correct, p.Played))
			scene.Entries = append(scene.Entries, matchcard.Entry{Name: p.Name, Rank: p.Place, Points: p.Rating()})
		}
	}
	lines = append(lines, "", h.Texts.Get("league.rules", locale, escapeHTML(chatZone(group).String())))
	return seasonView{text: strings.Join(lines, "\n"), scene: scene, offset: r.Offset, earlier: r.Earlier}
}

func (h *UpdateHandler) weekView(group chat.Settings, locale common.LocaleCode, r scoring.WeekReport, offset int) seasonView {
	period := r.Start.Format("02.01") + " — " + r.End.AddDate(0, 0, -1).Format("02.01.06")
	lines := []string{bold(h.Texts.Get("week.title", locale)) + " · " + escapeHTML(truncate(group.Title, 36)), period + " · " + escapeHTML(chatZone(group).String()), ""}
	done := 0
	goals := r.Goals()
	for _, goal := range goals {
		key := "week." + goal.Name
		status := "○ "
		if goal.Achieved {
			status = "✓ "
			done++
		}
		lines = append(lines, status+h.Texts.Get(key, locale, goal.Progress, goal.Target))
	}
	badgeKey := "week.badge" + strconv.Itoa(done)
	badge := h.Texts.Get(badgeKey, locale)
	lines = append(lines, "", bold(badge)+" · "+fmt.Sprintf("%d/%d", done, len(goals)), h.Texts.Get("week.note", locale, r.Predictions))
	scene := matchcard.Scene{Kind: "milestone", Header: h.Texts.Get("week.title", locale) + " · " + period, English: locale.Language() == "en", Score: fmt.Sprintf("%d/%d", done, len(goals)), Footer: badge, First: group.Title}
	if r.Predictions == 0 {
		scene = matchcard.Scene{}
	}
	return seasonView{text: strings.Join(lines, "\n"), scene: scene, offset: offset, earlier: r.Earlier}
}
