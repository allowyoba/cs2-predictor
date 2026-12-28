package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/widget"
)

// The leaderboard screens: period pickers, the standings themselves, and
// one person's own numbers within a chat.

// statsBreakdown renders "(exact-outcome-wrong)": how many predictions
// nailed the exact score, how many got only the winner right, and how many
// missed entirely — exact+outcome+wrong always sums to total. Shown next to
// a participant's points everywhere a leaderboard renders one, so the total
// is never the only visible number.
func statsBreakdown(exact, correct, total int) string {
	return fmt.Sprintf("(%d-%d-%d)", exact, correct-exact, total-correct)
}

func parseYearMonth(s string) (int, time.Month, error) {
	t, err := time.Parse("2006-01", s)
	if err != nil {
		return 0, 0, err
	}
	return t.Year(), t.Month(), nil
}

func (h *UpdateHandler) statsMenu(ctx context.Context, target replyTarget, settings chat.Settings) error {
	available, err := h.rankingMonths(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	if len(available) == 0 {
		rows := [][]InlineButton{{button(h.Texts.Get("stats.teams", settings.Locale), "rank:follows")}, {h.backButton(settings.Locale, "g:home")}}
		rows = append(h.oddsMenuRows(ctx, settings), rows...)
		text := h.Texts.Get("stats.choose", settings.Locale) + "\n\n" + h.Texts.Get("stats.empty", settings.Locale)
		if target.chatID != settings.ChatID {
			text = h.Texts.Get("stats.managed_choose", settings.Locale, escapeHTML(settings.Title)) + "\n\n" + h.Texts.Get("stats.empty", settings.Locale)
		}
		return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
	}
	latest := available[0]
	latestMonthLabel := fmt.Sprintf("%s %d", shortMonthName(latest.Month, settings.Locale), latest.Year)
	rows := [][]InlineButton{
		{button("📅 "+latestMonthLabel, fmt.Sprintf("stats:month:%04d-%02d:menu", latest.Year, latest.Month)), button("📆 "+strconv.Itoa(latest.Year), fmt.Sprintf("stats:year:%d:menu", latest.Year))},
		{button(h.Texts.Get("stats.all_time", settings.Locale), "stats:all"), button(h.Texts.Get("stats.event", settings.Locale), "stats:events")},
		{button(h.Texts.Get("stats.other_period", settings.Locale), "stats:years")},
		{button(h.Texts.Get("stats.teams", settings.Locale), "rank:follows")},
	}
	rows = append(rows, h.oddsMenuRows(ctx, settings)...)
	if target.chatID == settings.ChatID {
		if link, ok := h.statsDeepLink(settings.ChatID); ok {
			rows = append(rows, []InlineButton{urlButton(h.Texts.Get("stats.open_dm", settings.Locale), link)})
		}
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "g:home")})
	text := h.Texts.Get("stats.choose", settings.Locale)
	if target.chatID != settings.ChatID {
		text = h.Texts.Get("stats.managed_choose", settings.Locale, escapeHTML(settings.Title))
	}
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) yearMenu(ctx context.Context, target replyTarget, settings chat.Settings) error {
	available, err := h.rankingMonths(ctx, settings.ChatID)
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
		y := period.Year
		rows = append(rows, []InlineButton{
			button("📆 "+strconv.Itoa(y), fmt.Sprintf("stats:year:%d:years", y)),
			button(h.Texts.Get("stats.months_button", settings.Locale), fmt.Sprintf("stats:months:%d", y)),
		})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "g:stats")})
	text := bold(escapeHTML(h.Texts.Get("stats.year", settings.Locale)))
	if len(seen) == 0 {
		text += "\n\n" + h.Texts.Get("stats.empty", settings.Locale)
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func shortMonthName(m time.Month, locale common.LocaleCode) string {
	if locale == common.LocaleRU {
		return monthNamesRU[m-1]
	}
	return m.String()[:3]
}

func (h *UpdateHandler) monthMenu(ctx context.Context, target replyTarget, settings chat.Settings, year int) error {
	available, err := h.rankingMonths(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	var rows [][]InlineButton
	var row []InlineButton
	for _, period := range available {
		if period.Year != year {
			continue
		}
		label := shortMonthName(period.Month, settings.Locale)
		row = append(row, button("📅 "+label, fmt.Sprintf("stats:month:%04d-%02d:months:%d", year, period.Month, year)))
		if len(row) == 3 {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "stats:years")})
	text := bold(escapeHTML(fmt.Sprintf("%s · %d", h.Texts.Get("stats.month", settings.Locale), year)))
	if len(rows) == 1 {
		text += "\n\n" + h.Texts.Get("stats.empty", settings.Locale)
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) eventStatsMenu(ctx context.Context, target replyTarget, settings chat.Settings) error {
	ids, err := h.rankingEvents(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	if len(ids) > 20 {
		ids = ids[:20]
	}
	events, err := h.Catalog.FindEvents(ctx, ids)
	if err != nil {
		return err
	}
	byID := make(map[common.EventID]competition.Event, len(events))
	for _, event := range events {
		byID[event.ID] = event
	}

	ordered := make([]competition.Event, 0, len(ids))
	for _, id := range ids {
		if event, ok := byID[id]; ok {
			ordered = append(ordered, event)
		}
	}
	rows := h.gameSectionRows(ordered, settings.Locale, func(event competition.Event) []InlineButton {
		return []InlineButton{button(event.Tier.Badge()+truncate(event.Name, 48), "stats:event:"+event.ID.Value.String())}
	})
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "g:stats")})
	body := h.Texts.Get("stats.empty", settings.Locale)
	if len(rows) > 1 {
		body = bold(escapeHTML(h.Texts.Get("stats.event", settings.Locale)))
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, body), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) personalStats(ctx context.Context, target replyTarget, settings chat.Settings, from User, eventID common.EventID) error {
	policy, err := h.oddsRankingPolicy(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	extra, err := h.personalOddsText(ctx, settings, from.ID, eventID, policy)
	if err != nil {
		return err
	}
	final, err := h.majorFinalEnabled(ctx, settings.ChatID, eventID)
	if err != nil {
		return err
	}
	text := extra
	if policy.ShowStandard() || final {
		standings, err := h.Scoring.Leaderboard(ctx, settings.ChatID, scoring.ForEvent(eventID))
		if err != nil {
			return err
		}
		for _, s := range standings {
			if s.UserID.Value != from.ID {
				continue
			}
			text = fmt.Sprintf("%s %s\n%s · %s", bold(escapeHTML(s.DisplayName)), code(statsBreakdown(s.ExactPredictions, s.CorrectPredictions, s.Predictions)), code(fmt.Sprintf("#%d", s.Rank)), code(strconv.Itoa(s.Points)))
			if extra != "" {
				text += "\n\n" + extra
			}
			break
		}
	}
	if text == "" {
		text = h.Texts.Get("stats.empty", settings.Locale)
	}
	if final {
		line, err := h.personalMajorFinalLine(ctx, settings, eventID, from.ID)
		if err != nil {
			return err
		}
		text = bold(h.Texts.Get("major.all", settings.Locale)) + "\n" + text
		text = bold(h.Texts.Get("major.final", settings.Locale)) + "\n" + line + "\n\n" + text
	}
	back := "stats:events"
	if target.chatID.Value > 0 && callbackScopeFrom(ctx).chatID == nil {
		back = "me:results"
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), h.statsExit(settings.Locale, back))
}

// leaderboardRows uses a compact list: space-padded tables don't align reliably across
// Telegram clients, emoji and Unicode names.
//
// Mark the viewer with 👤; a zero user ID means no highlight. Event boards show
// their top-three prefixes; only period boards add aggregate medal counts.
func leaderboardRows(standings []scoring.UserStanding, viewer common.UserID, eventScoped bool) string {
	var b strings.Builder
	for i, s := range standings {
		name := truncate(s.DisplayName, 24)
		if i > 0 {
			b.WriteString("\n")
		}
		prefix := medalFor(s.Rank)
		if !eventScoped || s.Rank > 3 {
			prefix = fmt.Sprintf("%d.", s.Rank)
		}
		movement := standingMovement(s)
		if movement != "" {
			movement = " " + italic(movement)
		}
		viewerMark := ""
		if s.UserID == viewer {
			viewerMark = " · 👤"
		}
		fmt.Fprintf(&b, "%s %s %s%s · %s%s", prefix, bold(escapeHTML(name)),
			code(statsBreakdown(s.ExactPredictions, s.CorrectPredictions, s.Predictions)), movement, code(strconv.Itoa(s.Points)), viewerMark)
		fmt.Fprintf(&b, " · %d%%", s.AccuracyPercent())
		// The main line above is already close to a comfortable width on a
		// phone held in portrait orientation (rank/medal, a bold name up to
		// 24 chars, a code-formatted accuracy breakdown, an optional
		// movement arrow, and the points figure). Appending a medal-count
		// tail there risks an ugly mid-word wrap on a narrow screen, so —
		// mirroring betLine's own result-line/metadata-line split in
		// personal_bets.go — it gets its own indented, italicized sub-line
		// instead, and only when this board isn't event-scoped and the user
		// has a nonzero count to show.
		if !eventScoped {
			if medals := medalSummary(s); medals != "" {
				fmt.Fprintf(&b, "\n%s", italic(medals))
			}
		}
	}
	return b.String()
}

// medalSummary formats "🥇×N 🥈×N 🥉×N", the medal-type counts a user earned
// during the leaderboard's period, omitting zero-count types entirely — the
// same "don't show a meaningless zero" convention this codebase already
// applies elsewhere (e.g. the old TournamentWins > 0 gate). "×" reads as a
// multiplication mark separating glyph from count, and a single space between
// the (at most three) parts keeps the line short and scannable.
func medalSummary(s scoring.UserStanding) string {
	var parts []string
	if s.GoldMedals > 0 {
		parts = append(parts, fmt.Sprintf("🥇×%d", s.GoldMedals))
	}
	if s.SilverMedals > 0 {
		parts = append(parts, fmt.Sprintf("🥈×%d", s.SilverMedals))
	}
	if s.BronzeMedals > 0 {
		parts = append(parts, fmt.Sprintf("🥉×%d", s.BronzeMedals))
	}
	return strings.Join(parts, " ")
}

func standingMovement(s scoring.UserStanding) string {
	return rankChange(s.Rank, s.PreviousRank)
}

func rankChange(rank int, previous *int) string {
	if previous == nil || *previous == rank {
		return ""
	}
	if *previous > rank {
		return fmt.Sprintf("↑%d", *previous-rank)
	}
	return fmt.Sprintf("↓%d", rank-*previous)
}

func (h *UpdateHandler) statsExit(locale common.LocaleCode, backData string) *InlineKeyboard {
	return &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, backData)}}}
}

func statsFilterLabel(active bool, label string) string {
	if active {
		return "✓ " + label
	}
	return label
}

const leaderboardPageSize = 10

func statsBackCode(backData string) string {
	switch {
	case backData == "stats:years":
		return "y"
	case strings.HasPrefix(backData, "stats:months:"):
		return "m"
	default:
		return "r"
	}
}

func leaderboardPageData(period scoring.StatsPeriod, page int, backData string, orderOpt ...scoring.StandingOrder) string {
	order := scoring.OrderPoints
	if len(orderOpt) > 0 {
		order = orderOpt[0]
	}
	return appendOrder(appendGame(leaderboardPageBase(period, page, backData), period.Game), order)
}

func leaderboardPageBase(period scoring.StatsPeriod, page int, backData string) string {
	switch period.Kind {
	case scoring.PeriodYear:
		return fmt.Sprintf("stats:p:y:%d:%d:%s", period.Year, page, statsBackCode(backData))
	case scoring.PeriodMonth:
		return fmt.Sprintf("stats:p:m:%04d%02d:%d:%s", period.Year, period.Month, page, statsBackCode(backData))
	case scoring.PeriodEvent:
		return eventBoardRoute(period.EventID, page, backData)
	default:
		return fmt.Sprintf("stats:p:a:%d", page)
	}
}

func (h *UpdateHandler) leaderboardKeyboard(settings chat.Settings, period scoring.StatsPeriod, backData string, page, totalPages int, order scoring.StandingOrder, minSample, filtersOpen bool, viewerPage int) *InlineKeyboard {
	pageData := func(p scoring.StatsPeriod, n int, back string, sort scoring.StandingOrder) string {
		return sampleCallback(leaderboardPageData(p, n, back, sort), minSample)
	}

	// Switching period keeps whichever game is selected: the two filters
	// are independent, and losing one because the other was touched is the
	// classic way a filter bar becomes untrustworthy.
	monthData, yearData := "stats:years", "stats:years"
	switch period.Kind {
	case scoring.PeriodMonth:
		monthData = appendGame(fmt.Sprintf("stats:month:%04d-%02d:menu", period.Year, period.Month), period.Game)
		yearData = appendGame(fmt.Sprintf("stats:year:%d:menu", period.Year), period.Game)
	case scoring.PeriodYear:
		yearData = appendGame(fmt.Sprintf("stats:year:%d:menu", period.Year), period.Game)
	}
	allTimeData := appendGame("stats:all", period.Game)
	if order != scoring.OrderPoints || minSample {
		monthData, yearData, allTimeData = sortedPeriodShortcuts(period, backData, order, monthData, yearData, minSample)
	}

	rows := [][]InlineButton{
		{
			button(statsFilterLabel(period.Kind == scoring.PeriodMonth, h.Texts.Get("stats.month_short", settings.Locale)), monthData),
			button(statsFilterLabel(period.Kind == scoring.PeriodYear, h.Texts.Get("stats.year_short", settings.Locale)), yearData),
			button(statsFilterLabel(period.Kind == scoring.PeriodAllTime, h.Texts.Get("stats.all_time_short", settings.Locale)), allTimeData),
		},
		{button(statsFilterLabel(period.Kind == scoring.PeriodEvent, h.Texts.Get("stats.event", settings.Locale)), "stats:events")},
	}
	rows = append(rows, h.orderRows(settings.Locale, func(selected scoring.StandingOrder) string { return pageData(period, 0, backData, selected) }, order)...)
	var detailActions [][]InlineButton
	// Match-by-match results only make sense scoped to one tournament — a
	// month or a year can span many, so these two buttons only show on an
	// event-scoped leaderboard.

	if period.Kind == scoring.PeriodEvent {
		detailActions = append(detailActions, []InlineButton{
			button(h.Texts.Get("evbets.mine_button", settings.Locale), eventBetsMineCallback(period.EventID)),
			button(h.Texts.Get("evbets.pick_button", settings.Locale), eventParticipantPickerCallback(period.EventID, 0)),
		})
	}
	// The game filter sits directly under the period filter: both answer
	// "which slice of this chat am I looking at", and splitting them
	// across the screen would read as two unrelated controls.
	if row := h.statsGameFilterRow(settings, period, func(p scoring.StatsPeriod) string {
		return pageData(p, 0, backData, order)
	}); row != nil {
		rows = append(rows, row)
	}
	filterData := pageData(period, page, backData, order)
	filterRows := append(rows, []InlineButton{button(statsFilterLabel(minSample, h.Texts.Get("stats.sample", settings.Locale)), sampleCallback(leaderboardPageData(period, 0, backData, order), !minSample))})
	if filtersOpen {
		filterRows = append(filterRows, []InlineButton{h.backButton(settings.Locale, filterData)})
		return &InlineKeyboard{InlineKeyboard: filterRows}
	}
	rows = [][]InlineButton{{button(h.Texts.Get("stats.filters", settings.Locale)+" · "+h.Texts.Get(orderLabel(order), settings.Locale), strings.Replace(filterData, "stats:p:", "stats:f:", 1))}}
	rows = append(rows, detailActions...)
	if viewerPage >= 0 && viewerPage != page {
		rows = append(rows, []InlineButton{button(h.Texts.Get("stats.show_me", settings.Locale), pageData(period, viewerPage, backData, order))})
	}
	rows = append(rows, []InlineButton{
		button(h.Texts.Get("chart.points_button", settings.Locale), chartCallbackData(period)),
		button(h.Texts.Get("chart.rank_points_button", settings.Locale), rankChartCallbackData(period)),
	})
	if nav := paginationRow(page, totalPages, h.Texts.Get("stats.page", settings.Locale, page+1, totalPages), func(p int) string {
		return pageData(period, p, backData, order)
	}); nav != nil {
		rows = append(rows, nav)
	}
	// The scoring rules belong on the board that shows the scores. This is
	// where "why do I have that many points" is asked, and the
	// answer used to live one menu up, next to the command reference,
	// where nobody looking at a table would think to go.
	rows = append(rows, []InlineButton{
		button(h.Texts.Get("menu.rules", settings.Locale), "sr:"+strings.TrimPrefix(filterData, "stats:p:")),
		h.backButton(settings.Locale, backData),
	})
	return &InlineKeyboard{InlineKeyboard: rows}
}

//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled; tracked for a future dedicated refactor rather than fixed as a side effect of adding this linter
func (h *UpdateHandler) renderLeaderboard(ctx context.Context, target replyTarget, settings chat.Settings, period scoring.StatsPeriod, backData string, viewer common.UserID, pageOpt ...int) error {
	policy, err := h.oddsRankingPolicy(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	if !policy.ShowStandard() {
		page := 0
		if len(pageOpt) > 0 {
			page = pageOpt[0]
		}
		return h.renderOddsPeriod(ctx, target, settings, period, page, backData)
	}
	standings, err := h.Scoring.Leaderboard(ctx, settings.ChatID, period)
	if err != nil {
		return err
	}

	order := statsOrder(ctx)
	minSample := sampleFilter(ctx)
	if minSample {
		filtered := make([]scoring.UserStanding, 0, len(standings))
		for _, row := range standings {
			if row.Predictions >= 20 {
				filtered = append(filtered, row)
			}
		}
		standings = filtered
	}
	widgetStandings := append([]scoring.UserStanding(nil), standings...)
	standings = scoring.OrderStandings(standings, order)
	page := 0
	if len(pageOpt) > 0 && pageOpt[0] > 0 {
		page = pageOpt[0]
	}
	totalPages := 1
	if len(standings) > 0 {
		totalPages = (len(standings) + leaderboardPageSize - 1) / leaderboardPageSize
	}
	if page >= totalPages {
		page = totalPages - 1
	}

	viewerIndex := -1
	for i := range standings {
		if standings[i].UserID == viewer {
			viewerIndex = i
			break
		}
	}

	start := page * leaderboardPageSize
	end := start + leaderboardPageSize
	if end > len(standings) {
		end = len(standings)
	}
	visible := standings[start:end]
	body := h.Texts.Get("stats.empty", settings.Locale)
	if len(visible) > 0 {
		body = leaderboardRows(visible, viewer, period.Kind == scoring.PeriodEvent)
	}
	viewerVisible := viewerIndex >= start && viewerIndex < end
	if viewerIndex >= 0 && !viewerVisible {
		viewerStanding := standings[viewerIndex]
		movement := standingMovement(viewerStanding)
		if movement != "" {
			movement = " " + italic(movement)
		}
		breakdown := statsBreakdown(viewerStanding.ExactPredictions, viewerStanding.CorrectPredictions, viewerStanding.Predictions)
		body += "\n\n────────\n" + h.Texts.Get("stats.you", settings.Locale, viewerStanding.Rank, viewerStanding.Points, movement, breakdown)
	}

	periodName, err := h.periodName(ctx, settings, period)
	if err != nil {
		return err
	}
	// A board narrowed to one game must say so in its own title: the rows
	// look identical either way, and "first place" means something
	// different in each.
	periodName += h.statsGameSuffix(settings, period)
	if order != scoring.OrderPoints {
		periodName += " · " + h.Texts.Get(orderLabel(order), settings.Locale)
	}
	var text string
	if target.chatID != settings.ChatID {
		text = h.Texts.Get("stats.managed_title", settings.Locale, escapeHTML(settings.Title), escapeHTML(periodName)) + "\n\n" + body
	} else {
		text = h.Texts.Get("stats.title", settings.Locale, escapeHTML(periodName)) + "\n\n" + body
	}
	text += "\n\n" + h.Texts.Get("stats.accuracy_note", settings.Locale)
	filterSummary := h.Texts.Get(orderLabel(order), settings.Locale)
	if minSample {
		filterSummary += " · " + h.Texts.Get("stats.sample", settings.Locale)
	}
	blocks := []any{richParagraph(escapeHTML(settings.Title + " · " + periodName)), richParagraph(escapeHTML(filterSummary))}
	if viewerIndex >= 0 {
		blocks = append(blocks, richDetails(h.Texts.Get("stats.you", settings.Locale, standings[viewerIndex].Rank, standings[viewerIndex].Points, "", statsBreakdown(standings[viewerIndex].ExactPredictions, standings[viewerIndex].CorrectPredictions, standings[viewerIndex].Predictions)), []any{sortedLeaderboardTable(h.Texts, settings.Locale, standings[viewerIndex:viewerIndex+1], viewer, order)}))
	}
	blocks = append(blocks, sortedLeaderboardTable(h.Texts, settings.Locale, visible, viewer, order))
	blocks = append(blocks, aiLeaderboardHint(h.Texts, settings.Locale, visible)...)
	blocks = append(blocks, richDetails(h.Texts.Get("menu.rules", settings.Locale), []any{richParagraph(h.Texts.Get("stats.accuracy_note", settings.Locale))}))
	var oddsPreview []scoring.UserStanding
	if policy.ShowOdds() {
		if reader, ok := h.Odds.(oddsPeriodReader); ok {
			rows, err := reader.OddsLeaderboardPeriod(ctx, settings.ChatID, period)
			if err != nil {
				return err
			}
			oddsPreview = rows[:min(5, len(rows))]
			if len(oddsPreview) > 0 {
				text += "\n\n" + h.Texts.Get("odds.title", settings.Locale) + "\n" + oddsRows(oddsPreview)
				blocks = append(blocks, richDetails(h.Texts.Get("odds.title", settings.Locale), []any{richParagraph(oddsRows(oddsPreview))}))
			}
		}
	}
	viewerPage := -1
	if viewerIndex >= 0 {
		viewerPage = viewerIndex / leaderboardPageSize
	}
	filtersOpen, _ := ctx.Value(statsFiltersKey{}).(bool)
	if order == scoring.OrderPoints && page == 0 {
		ctx = h.leaderboardCard(ctx, settings.ChatID, settings.Locale, periodName, visible)
	}
	ctx = withWidget(ctx, h.Widgets, settings.ChatID, widget.View{MinPredictions: map[bool]int{true: 20, false: 0}[minSample], Kind: "leaderboard", Title: settings.Title + " · " + periodName, Locale: string(settings.Locale), Period: period, Order: map[scoring.StandingOrder]string{scoring.OrderPoints: "p", scoring.OrderAccuracy: "a", scoring.OrderMedals: "m", scoring.OrderPredictions: "n"}[order], Panels: appendOddsPanel(standingWidgetPanels(h.Texts.Get("rich.participant", settings.Locale), widgetStandings), h.Texts.Get("odds.title", settings.Locale), oddsPreview)})
	kb := h.leaderboardKeyboard(settings, period, backData, page, totalPages, order, minSample, filtersOpen, viewerPage)
	last := len(kb.InlineKeyboard) - 1
	exit := kb.InlineKeyboard[last]
	kb.InlineKeyboard = kb.InlineKeyboard[:last]
	if policy.ShowOdds() && h.Odds != nil {
		kb.InlineKeyboard = append(kb.InlineKeyboard, []InlineButton{button(h.Texts.Get("odds.full", settings.Locale), oddsBoardRoute(period, 0, backData))})
	}
	if period.Kind == scoring.PeriodEvent {
		on, err := h.majorFinalEnabled(ctx, settings.ChatID, period.EventID)
		if err != nil {
			return err
		}
		if on {
			kb.InlineKeyboard = append(kb.InlineKeyboard, []InlineButton{button(h.Texts.Get("major.final", settings.Locale), majorFinalCallback(period.EventID, 0))})
		}
	}
	kb.InlineKeyboard = append(kb.InlineKeyboard, exit)
	return h.respond(richContext(ctx, blocks), target, text, kb)
}

func (h *UpdateHandler) periodName(ctx context.Context, settings chat.Settings, period scoring.StatsPeriod) (string, error) {
	switch period.Kind {
	case scoring.PeriodYear:
		return h.Texts.Get("stats.period_year", settings.Locale, period.Year), nil
	case scoring.PeriodMonth:
		monthYear := fmt.Sprintf("%s %d", shortMonthName(period.Month, settings.Locale), period.Year)
		return h.Texts.Get("stats.period_month", settings.Locale, monthYear), nil
	case scoring.PeriodEvent:
		event, err := h.Catalog.FindEvent(ctx, period.EventID)
		if err != nil {
			return "", err
		}
		if event != nil {
			return event.Name, nil
		}
		return h.Texts.Get("stats.period_event", settings.Locale), nil
	default:
		return h.Texts.Get("stats.period_all", settings.Locale), nil
	}
}

func sortedPeriodShortcuts(period scoring.StatsPeriod, back string, order scoring.StandingOrder, month, year string, sample bool) (string, string, string) {
	if period.Kind == scoring.PeriodMonth {
		month = sampleCallback(leaderboardPageData(period, 0, back, order), sample)
	}
	if period.Kind == scoring.PeriodMonth || period.Kind == scoring.PeriodYear {
		year = sampleCallback(leaderboardPageData(scoring.ForYear(period.Year).ForGame(period.Game), 0, "g:stats", order), sample)
	}
	return month, year, sampleCallback(leaderboardPageData(scoring.AllTime().ForGame(period.Game), 0, "g:stats", order), sample)
}

func aiLeaderboardHint(texts *Texts, locale common.LocaleCode, rows []scoring.UserStanding) []any {
	for _, row := range rows {
		if row.AI != nil {
			return []any{richParagraph(texts.Get("ai.hint", locale))}
		}
	}
	return nil
}
