package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/widget"
	"fmt"
	"github.com/google/uuid"
	"slices"
	"strconv"
	"strings"
	"time"
)

type oddsPeriodReader interface {
	OddsLeaderboardPeriod(context.Context, common.ChatID, scoring.StatsPeriod) ([]scoring.UserStanding, error)
}

func (h *UpdateHandler) oddsRankingPolicy(ctx context.Context, id common.ChatID) (prediction.OddsPolicy, error) {
	if s, ok := h.Odds.(prediction.OddsPolicyStore); ok {
		return s.OddsPolicy(ctx, id)
	}
	return prediction.DefaultOddsPolicy(), nil
}
func oddsRows(rows []scoring.UserStanding) string {
	lines := []string{}
	for _, s := range rows {
		lines = append(lines, fmt.Sprintf("%d. %s — <b>%+d</b> · %d/%d", s.Rank, escapeHTML(s.DisplayName), s.Points, s.ExactPredictions, s.Predictions))
	}
	return strings.Join(lines, "\n")
}
func oddsPeriodCallback(p scoring.StatsPeriod, page int) string {
	kind, value := "a", "-"
	switch p.Kind {
	case scoring.PeriodEvent:
		kind = "e"
		value = strings.ReplaceAll(p.EventID.Value.String(), "-", "")
	case scoring.PeriodMonth:
		kind = "m"
		value = fmt.Sprintf("%04d%02d", p.Year, p.Month)
	case scoring.PeriodYear:
		kind = "y"
		value = strconv.Itoa(p.Year)
	case scoring.PeriodDay:
		kind = "d"
		value = p.Day.Format("20060102")
	}
	return fmt.Sprintf("stats:ob:%s:%s:%s:%d", kind, value, p.Game, page)
}
func (h *UpdateHandler) oddsPeriodRoute(ctx context.Context, target replyTarget, settings chat.Settings, data string) error {
	parts := strings.Split(strings.TrimPrefix(data, "stats:ob:"), ":")
	if len(parts) != 4 {
		return newValidationError("invalid ranking")
	}
	period := scoring.AllTime()
	switch parts[0] {
	case "a":
	case "e":
		id, err := uuid.Parse(parts[1])
		if err != nil {
			return newValidationError("invalid event")
		}
		period = scoring.ForEvent(common.EventID{Value: id})
	case "y":
		y, err := strconv.Atoi(parts[1])
		if err != nil || !validOddsYear(y) {
			return newValidationError("invalid year")
		}
		period = scoring.ForYear(y)
	case "m":
		d, err := time.Parse("200601", parts[1])
		if err != nil {
			return newValidationError("invalid month")
		}
		period = scoring.ForMonth(d.Year(), d.Month())
	case "d":
		d, err := time.Parse("20060102", parts[1])
		if err != nil {
			return newValidationError("invalid day")
		}
		period.Kind = scoring.PeriodDay
		period.Day = d
	default:
		return newValidationError("invalid period")
	}
	if parts[2] != "" && !slices.Contains(competition.Games, competition.GameCode(parts[2])) {
		return newValidationError("invalid game")
	}
	period.Game = competition.GameCode(parts[2])
	page, err := strconv.ParseUint(parts[3], 10, 31)
	if err != nil {
		return newValidationError("invalid ranking page")
	}
	return h.renderOddsPeriod(ctx, target, settings, period, int(page), "g:stats")
}
func oddsBoardRoute(period scoring.StatsPeriod, page int, back string) string {
	if period.Kind == scoring.PeriodEvent && strings.HasPrefix(back, "tour:") {
		return strings.Replace(eventBoardRoute(period.EventID, page, back), "stats:p:e:", "stats:ob:t:", 1)
	}
	return oddsPeriodCallback(period, page)
}

func (h *UpdateHandler) renderOddsPeriod(ctx context.Context, target replyTarget, settings chat.Settings, period scoring.StatsPeriod, page int, back string) error {
	policy, err := h.oddsRankingPolicy(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	if !policy.ShowOdds() {
		return h.respond(ctx, target, h.Texts.Get("odds.hidden", settings.Locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(settings.Locale, back)}}})
	}
	reader, ok := h.Odds.(oddsPeriodReader)
	if !ok {
		return nil
	}
	rows, err := reader.OddsLeaderboardPeriod(ctx, settings.ChatID, period)
	if err != nil {
		return err
	}
	pages := max(1, (len(rows)+leaderboardPageSize-1)/leaderboardPageSize)
	page = max(0, min(page, pages-1))
	start := page * leaderboardPageSize
	visible := rows[start:min(start+leaderboardPageSize, len(rows))]
	body := oddsDetails(visible, settings.Locale)
	if body == "" {
		body = h.Texts.Get("stats.empty", settings.Locale)
	}
	title, err := h.periodName(ctx, settings, period)
	if err != nil {
		return err
	}
	text := h.Texts.Get("odds.title", settings.Locale) + " · " + escapeHTML(title) + "\n\n" + body + "\n\n" + h.Texts.Get("odds.rules", settings.Locale)
	kb := [][]InlineButton{}
	if nav := paginationRow(page, pages, h.Texts.Get("stats.page", settings.Locale, page+1, pages), func(n int) string { return oddsBoardRoute(period, n, back) }); nav != nil {
		kb = append(kb, nav)
	}
	if policy.ShowStandard() {
		kb = append(kb, []InlineButton{button(h.Texts.Get("odds.standard", settings.Locale), leaderboardPageData(period, 0, back, scoring.OrderPoints))})
	}
	kb = append(kb, []InlineButton{h.backButton(settings.Locale, back)})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: kb})
}

func validOddsYear(year int) bool { return year >= 2000 && year <= 2100 }

func (h *UpdateHandler) oddsMenuRows(ctx context.Context, settings chat.Settings) [][]InlineButton {
	if _, ok := h.Odds.(oddsPeriodReader); !ok {
		return nil
	}
	rows := [][]InlineButton{{button(h.Texts.Get("odds.contests", settings.Locale), "odds:contests")}}
	policy, err := h.oddsRankingPolicy(ctx, settings.ChatID)
	if err == nil && policy.ShowOdds() {
		rows = append(rows, []InlineButton{button(h.Texts.Get("odds.full", settings.Locale), oddsPeriodCallback(scoring.AllTime(), 0))})
	}
	return rows
}

func appendOddsPanel(panels []widget.Panel, title string, rows []scoring.UserStanding) []widget.Panel {
	if len(rows) == 0 {
		return panels
	}
	return append(panels, widget.Panel{Title: title, Rows: standingWidgetRows(rows)})
}

func oddsRankingTitle(locale string) string {
	if common.LocaleFrom(locale).Language() == "en" {
		return "Odds ranking"
	}
	return "Рейтинг по коэффициентам"
}

type oddsAvailabilityReader interface {
	AvailableOddsMonths(context.Context, common.ChatID, bool) ([]scoring.StatsMonth, error)
	AvailableOddsEventIDs(context.Context, common.ChatID, bool) ([]common.EventID, error)
}

func (h *UpdateHandler) rankingMonths(ctx context.Context, id common.ChatID) ([]scoring.StatsMonth, error) {
	policy, err := h.oddsRankingPolicy(ctx, id)
	if err != nil {
		return nil, err
	}
	if reader, ok := h.Odds.(oddsAvailabilityReader); ok && policy.ShowOdds() {
		return reader.AvailableOddsMonths(ctx, id, policy.ShowStandard())
	}
	return h.Scoring.AvailableMonths(ctx, id)
}
func (h *UpdateHandler) rankingEvents(ctx context.Context, id common.ChatID) ([]common.EventID, error) {
	policy, err := h.oddsRankingPolicy(ctx, id)
	if err != nil {
		return nil, err
	}
	if reader, ok := h.Odds.(oddsAvailabilityReader); ok && policy.ShowOdds() {
		return reader.AvailableOddsEventIDs(ctx, id, policy.ShowStandard())
	}
	return h.Scoring.AvailableEventIDs(ctx, id)
}

func (h *UpdateHandler) personalOddsText(ctx context.Context, settings chat.Settings, user int64, event common.EventID, policy prediction.OddsPolicy) (string, error) {
	if !policy.ShowOdds() {
		return "", nil
	}
	reader, ok := h.Odds.(oddsPeriodReader)
	if !ok {
		return "", nil
	}
	rows, err := reader.OddsLeaderboardPeriod(ctx, settings.ChatID, scoring.ForEvent(event))
	if err != nil {
		return "", err
	}
	for _, r := range rows {
		if r.UserID.Value == user {
			return h.Texts.Get("odds.title", settings.Locale) + "\n" + oddsDetails([]scoring.UserStanding{r}, settings.Locale), nil
		}
	}
	return "", nil
}

func oddsDetails(rows []scoring.UserStanding, locale common.LocaleCode) string {
	var lines []string
	for _, s := range rows {
		result := scoring.VirtualReturn(s.Points, s.Predictions)
		if result == nil {
			continue
		}
		values := fmt.Sprintf("<b>%+.2f</b> · ROI %+.1f%%", result.Balance, result.ROI)
		if locale == common.LocaleRU {
			values = strings.ReplaceAll(values, ".", ",")
		}
		lines = append(lines, fmt.Sprintf("%d. %s · %d/%d\n%s", s.Rank, escapeHTML(s.DisplayName), s.ExactPredictions, s.Predictions, values))
	}
	return strings.Join(lines, "\n")
}
