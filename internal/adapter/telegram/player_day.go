package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

type playerView struct {
	aiStates map[common.PollID]common.AIState
	scoring.PlayerDay
	group       chat.Settings
	page        int
	otherGroups bool
	zone        *time.Location
}

func (h *UpdateHandler) playerView(ctx context.Context, user common.UserID, id common.ChatID, page int, cycle bool) (*playerView, error) {
	reader, ok := h.Scoring.(scoring.PlayerDayReader)
	if !ok || h.Authorization == nil {
		return nil, nil
	}
	groups, err := reader.PlayerGroups(ctx, user, h.Clock.Now())
	if err != nil {
		return nil, err
	}
	group, err := h.playerGroup(ctx, user, playerCandidates(groups, id, cycle))
	if err != nil || group == nil {
		return nil, err
	}
	candidate := group.ChatID
	zone := h.userZone(ctx, user)
	now := h.Clock.Now()
	day, err := reader.PlayerDay(ctx, user, candidate, now, zone, page)
	if err != nil {
		return nil, err
	}
	if page > 0 && len(day.Open) == 0 {
		page = 0
		day, err = reader.PlayerDay(ctx, user, candidate, h.Clock.Now(), zone, 0)
		if err != nil {
			return nil, err
		}
	}
	return &playerView{PlayerDay: day, group: *group, page: page, zone: zone, otherGroups: hasOtherGroup(groups, candidate)}, nil
}

func (h *UpdateHandler) playerGroup(ctx context.Context, user common.UserID, candidates []common.ChatID) (*chat.Settings, error) {
	var unavailable error
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		group, err := h.readableGroup(ctx, candidate, user)
		if err != nil {
			unavailable = err
			continue
		}
		if group != nil {
			return group, nil
		}
	}
	return nil, unavailable
}

func hasOtherGroup(groups []common.ChatID, id common.ChatID) bool {
	for _, other := range groups {
		if other != id {
			return true
		}
	}
	return false
}

func playerCandidates(groups []common.ChatID, id common.ChatID, cycle bool) []common.ChatID {
	if id.Value != 0 && !cycle {
		return []common.ChatID{id}
	}
	if cycle {
		for i, group := range groups {
			if group == id {
				groups = append(append([]common.ChatID{}, groups[i+1:]...), groups[:i+1]...)
				break
			}
		}
	}
	return groups[:min(4, len(groups))]
}

func playerCallback(id common.ChatID, page int) string {
	return "me:day:" + strconv.FormatInt(id.Value, 36) + ":" + strconv.Itoa(page)
}

func (h *UpdateHandler) playerCallback(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, data string) error {
	token, raw, ok := strings.Cut(strings.TrimPrefix(data, "me:day:"), ":")
	id, err := strconv.ParseInt(token, 36, 64)
	page, parseErr := strconv.Atoi(raw)
	if !ok || err != nil || parseErr != nil || id >= 0 || page < -1 || page > 1000 {
		return newValidationError("invalid player page")
	}
	return h.openPlayerDay(ctx, target, user, locale, common.ChatID{Value: id}, max(0, page), page < 0)
}

func (h *UpdateHandler) openPlayerDay(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, id common.ChatID, page int, cycle bool) error {
	if target.chatID.Value != user.Value || user.Value <= 0 {
		return chat.ErrAccessDenied
	}
	view, err := h.playerView(ctx, user, id, page, cycle)
	if err != nil {
		return err
	}
	if view == nil {
		if id.Value != 0 && !cycle {
			common.DenyNavigation(ctx)
		}
		return h.respond(ctx, target, h.Texts.Get("day.unavailable", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, "d:home")}}})
	}
	h.loadPlayerAIStates(ctx, user, view)
	text, rows := h.playerContent(view, locale, true)
	origin := "d" + strconv.FormatInt(int64(view.page), 36)
	if row := h.competitionsRow(locale, origin, view.group.ChatID); len(row) > 0 {
		rows = append(rows, row)
	}
	var tools []InlineButton
	if _, ok := h.Scoring.(scoring.PlayerProgressReader); ok {
		tools = append(tools, button(h.Texts.Get("records.title", locale), seasonRoute(origin, "records", view.group.ChatID, 0)))
	}
	if _, ok := h.Chats.(subscription.FavoriteRepository); ok {
		tools = append(tools, button(h.Texts.Get("favorites.title", locale), favoriteListRoute("d"+strconv.FormatInt(int64(view.page), 36), view.group.ChatID, 0)))
	}
	if len(tools) > 0 {
		rows = append(rows, tools)
	}
	if row := h.miniAppRow(ctx, user, locale, view.group.ChatID); row != nil {
		rows = append(rows, row)
	}
	rows = append(rows, []InlineButton{h.backButton(locale, dashboardRoute("home", view.group.ChatID))})
	ctx = h.playerCard(ctx, view, locale, text)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) loadPlayerAIStates(ctx context.Context, user common.UserID, view *playerView) {
	reader, ok := h.Scoring.(common.AIStateReader)
	if !ok {
		return
	}
	var ids []common.PollID
	for _, item := range view.Waiting {
		if item.ChatID == view.group.ChatID && !item.PollClosed {
			ids = append(ids, item.PollID)
		}
	}
	if len(ids) == 0 {
		return
	}
	limited, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	states, err := reader.AIStates(limited, user, ids)
	if err == nil {
		view.aiStates = states
	}
}

func (h *UpdateHandler) playerCard(ctx context.Context, view *playerView, locale common.LocaleCode, text string) context.Context {
	if view.Standing.Predictions == 0 || h.Cards == nil {
		return ctx
	}
	row := view.Standing
	scene := matchcard.Scene{Kind: "player", English: locale.Language() == "en", Header: h.Texts.Get("day.title", locale) + " · " + h.Clock.Now().In(view.zone).Format("02.01"),
		Footer: view.group.Title, Detail: h.Texts.Get("day.card_detail", locale, view.Streak, view.SettledToday), Entries: []matchcard.Entry{{Rank: row.Rank, Previous: row.PreviousRank, Points: view.PointsToday, Predictions: row.Predictions, Correct: row.CorrectPredictions}}}
	return withCard(richContext(ctx, []any{richParagraph(text)}), h.Cards, view.group.ChatID, scene)
}

func (h *UpdateHandler) playerContent(view *playerView, locale common.LocaleCode, full bool) (string, [][]InlineButton) {
	id := view.group.ChatID
	title := bold(escapeHTML(truncate(view.group.Title, 50)))
	if !full {
		return h.playerSummary(view, locale, title)
	}
	lines := []string{bold(h.Texts.Get("day.title", locale)) + " · " + title}
	rows := [][]InlineButton{}
	for _, poll := range view.Open[:min(scoring.PlayerPageSize, len(view.Open))] {
		if poll.ChatID != id || !h.Clock.Now().Before(poll.ClosesAt) {
			continue
		}
		when := poll.ClosesAt.In(view.zone).Format("02.01 15:04")
		label := h.Texts.Get("upcoming.vote_until", locale, when, truncate(poll.First, 14), truncate(poll.Second, 14))
		if link := common.TelegramMessageURL(id.Value, &poll.MessageID, poll.TopicID); link != "" {
			rows = append(rows, []InlineButton{urlButton(label, link)})
		} else {
			lines = append(lines, escapeHTML(label))
		}
	}
	if len(rows) > 0 {
		lines = append(lines, h.Texts.Get("day.pending", locale, escapeHTML(view.zone.String())))
	} else if len(lines) == 1 && len(view.Waiting) == 0 {
		lines = append(lines, h.Texts.Get("day.caught_up", locale))
	}
	nav := []InlineButton{}
	if view.page > 0 {
		nav = append(nav, button(h.Texts.Get("day.previous", locale), playerCallback(id, view.page-1)))
	}
	if len(view.Open) > scoring.PlayerPageSize {
		nav = append(nav, button(h.Texts.Get("day.more", locale), playerCallback(id, view.page+1)))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	lines = append(lines, h.dayWaiting(view, locale, full)...)
	lines = append(lines, h.dayResults(view, locale, full)...)
	controls := []InlineButton{button(h.Texts.Get("day.refresh", locale), playerCallback(id, view.page))}
	if view.otherGroups {
		controls = append(controls, button(h.Texts.Get("day.switch", locale), playerCallback(id, -1)))
	}
	rows = append(rows, controls)
	return strings.Join(lines, "\n"), rows
}

func (h *UpdateHandler) playerSummary(view *playerView, locale common.LocaleCode, title string) (string, [][]InlineButton) {
	id := view.group.ChatID
	lines := []string{title}
	var rows [][]InlineButton
	now := h.Clock.Now()
	for _, poll := range view.Open {
		if poll.ChatID != id || !now.Before(poll.ClosesAt) {
			continue
		}
		first, second := dashboardName(poll.First, 21), dashboardName(poll.Second, 21)
		when := poll.ClosesAt.In(view.zone).Format("02.01 15:04 MST")
		deadline := h.Texts.Get("private.vote_before", locale, nativeTime(poll.ClosesAt, when))
		lines = append(lines, bold(escapeHTML(first+" — "+second))+" · "+deadline)
		if len(rows) == 0 {
			if link := common.TelegramMessageURL(id.Value, &poll.MessageID, poll.TopicID); link != "" {
				label := h.Texts.Get("dashboard.predict", locale, truncate(first, 12), truncate(second, 12))
				rows = append(rows, []InlineButton{primaryLink(label, link)})
			}
		}
		if len(lines) == 3 {
			break
		}
	}
	if len(lines) == 1 {
		if waiting := h.dayWaiting(view, locale, false); len(waiting) > 0 {
			lines = append(lines, waiting...)
		} else {
			lines = append(lines, h.Texts.Get("day.caught_up", locale))
		}
	}
	lines = append(lines, h.dayResults(view, locale, false)...)

	return strings.Join(lines, "\n"), rows
}

func predictionEditLink(item scoring.ActivePrediction, now time.Time) string {
	if !item.CanChangeVote(now) {
		return ""
	}
	return common.TelegramMessageURL(item.ChatID.Value, item.PollMessageID, item.PollTopicID)
}

func (h *UpdateHandler) predictionTime(item scoring.ActivePrediction, locale common.LocaleCode, zone *time.Location, now time.Time) string {
	if item.IsLive() {
		return h.Texts.Get("upcoming.live", locale)
	}
	if item.ScheduledAt == nil {
		return h.Texts.Get("day.time_unknown", locale)
	}
	if !item.ScheduledAt.After(now) {
		return h.Texts.Get("day.awaiting_start", locale)
	}
	when := nativeTime(*item.ScheduledAt, item.ScheduledAt.In(zone).Format("02.01 15:04 MST"))
	if item.Status == competition.MatchPostponed {
		return h.Texts.Get("dashboard.postponed", locale) + " · " + h.Texts.Get("day.tentative", locale, when)
	}
	return when
}

func (h *UpdateHandler) dayWaiting(view *playerView, locale common.LocaleCode, full bool) []string {
	var lines []string
	now := h.Clock.Now()
	heading := "day.waiting"
	if view.page == 0 && len(view.Open) == 0 {
		for _, item := range view.Waiting {
			if item.ChatID == view.group.ChatID && item.CanChangeVote(now) {
				heading = "day.answered"
				break
			}
		}
	}
	for _, item := range view.Waiting {
		if item.ChatID != view.group.ChatID {
			continue
		}
		if len(lines) == 0 {
			lines = append(lines, h.Texts.Get(heading, locale))
		}
		name := escapeHTML(truncate(item.FirstTeamName, 21) + " — " + truncate(item.SecondTeamName, 21))
		line := name + " · " + code(item.PredictedScore.String()) + " · " + h.predictionTime(item, locale, view.zone, now)
		if url := predictionEditLink(item, now); url != "" {
			line += " · " + link(url, h.Texts.Get("day.change", locale))
		}
		lines = append(lines, line)
		if !full {
			break
		}
		if hint := h.predictionHint(item, view.aiStates[item.PollID], locale); hint != "" {
			lines = append(lines, hint)
		}
	}
	return lines
}

func (h *UpdateHandler) predictionHint(item scoring.ActivePrediction, state common.AIState, locale common.LocaleCode) string {
	if item.PollClosed {
		if !item.VotingOpen && item.TotalVotes > 1 {
			return h.consensusLine(locale, item.Consensus, item.FirstTeamName, item.SecondTeamName, item.SameChoice, item.TotalVotes)
		}
		return ""
	}
	if state.Status == "" || state.Status == "DISABLED" {
		return ""
	}
	key := "ui.ai_" + strings.ToLower(state.Status)
	if text := h.Texts.Get(key, locale); text != key {
		return italic(escapeHTML(text))
	}
	return ""
}

func dayMatchKey(n int, locale common.LocaleCode) string {
	if n == 1 {
		return "day.match_one"
	}
	if locale == common.LocaleRU && (n%100 < 11 || n%100 > 14) {
		switch n % 10 {
		case 1:
			return "day.match_one"
		case 2, 3, 4:
			return "day.match_few"
		}
	}
	return "day.match_many"
}

func (h *UpdateHandler) dayResults(view *playerView, locale common.LocaleCode, full bool) []string {
	row := view.Standing
	if row.Predictions == 0 {
		return []string{h.Texts.Get("day.first", locale)}
	}
	var lines []string
	if n := view.SettledToday; n > 0 {
		lines = append(lines, h.Texts.Get("day.points", locale, view.PointsToday, n, h.Texts.Get(dayMatchKey(n, locale), locale)))
	}
	if full {
		for _, item := range view.Results {
			line := escapeHTML(truncate(item.First, 18)+" — "+truncate(item.Second, 18)) + " · " + h.Texts.Get("day.result", locale, item.Predicted.String(), item.Actual.String(), item.Points)
			if item.Corrected {
				line += " · " + h.Texts.Get("result.group_corrected", locale)
			}
			lines = append(lines, line)
			if item.Total > 1 {
				lines = append(lines, h.consensusLine(locale, item.Consensus, item.First, item.Second, item.Same, item.Total))
			}
		}
	}
	movement := ""
	if prev := row.PreviousRank; prev != nil && *prev != row.Rank {
		movement = " (" + h.Texts.Get("day.since", locale, fmt.Sprintf("%+d", *prev-row.Rank)) + ")"
	}
	lines = append(lines, h.Texts.Get("day.rank", locale, row.Rank, movement, row.Points))
	if full {
		lines = append(lines, h.Texts.Get("day.form", locale, row.AccuracyPercent(), row.Predictions, view.Streak))
	}
	return lines
}

func (h *UpdateHandler) consensusLine(locale common.LocaleCode, c *scoring.PollConsensus, first, second string, same, total int) string {
	text := h.Texts.Get("day.same", locale, same, total)
	if c == nil {
		return italic(text)
	}
	if c.Majority == "" {
		return italic(text + " · " + h.Texts.Get("day.split", locale))
	}
	name := h.Texts.Get("day.draw", locale)
	if c.Majority == competition.OutcomeFirst {
		name = escapeHTML(truncate(first, 20))
	}
	if c.Majority == competition.OutcomeSecond {
		name = escapeHTML(truncate(second, 20))
	}
	key := "day.agreed"
	if !c.Agreed {
		key = "day.opposite"
	}
	return italic(text + " · " + h.Texts.Get(key, locale, name, c.Votes, c.Total))
}
