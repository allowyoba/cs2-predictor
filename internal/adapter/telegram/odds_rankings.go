package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/widget"
	"fmt"
	"strings"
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

type oddsBoardKey struct{}

func oddsBoardRoute(period scoring.StatsPeriod, page int, back string) string {
	return strings.Replace(leaderboardPageData(period, page, back), "rank:p:", "rank:k:", 1)
}

func (h *UpdateHandler) rankingTabs(settings chat.Settings, period scoring.StatsPeriod, page int, back string, odds bool) []InlineButton {
	points := h.Texts.Get("dashboard.points", settings.Locale)
	coeff := h.Texts.Get("dashboard.odds", settings.Locale)
	if odds {
		coeff = "✓ " + coeff
	} else {
		points = "✓ " + points
	}
	return []InlineButton{button(points, leaderboardPageData(period, page, back)), button(coeff, oddsBoardRoute(period, page, back))}
}

func (h *UpdateHandler) renderOddsPeriod(ctx context.Context, target replyTarget, settings chat.Settings, period scoring.StatsPeriod, page int, back string, viewer common.UserID, policy prediction.OddsPolicy) error {
	if !policy.ShowOdds() {
		return h.respond(ctx, target, h.Texts.Get("odds.hidden", settings.Locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(settings.Locale, back)}}})
	}
	reader, ok := h.Odds.(oddsPeriodReader)
	if !ok {
		return h.refuse(ctx, target, settings.Locale, back)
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
	if target.chatID != settings.ChatID {
		for i, row := range rows {
			if row.UserID == viewer && (i < start || i >= start+len(visible)) {
				body += "\n\n" + oddsDetails(rows[i:i+1], settings.Locale)
				break
			}
		}
	}
	if body == "" {
		body = h.Texts.Get("stats.empty", settings.Locale)
	}
	title, err := h.periodName(ctx, settings, period)
	if err != nil {
		return err
	}
	text := h.Texts.Get("odds.title", settings.Locale) + " · " + escapeHTML(title+h.statsGameSuffix(settings, period)) + "\n\n" + body + "\n\n" + h.Texts.Get("odds.rules", settings.Locale)
	kb := [][]InlineButton{}
	if nav := paginationRow(page, pages, h.Texts.Get("stats.page", settings.Locale, page+1, pages), func(n int) string { return oddsBoardRoute(period, n, back) }); nav != nil {
		kb = append(kb, nav)
	}
	if policy.ShowStandard() {
		kb = append(kb, h.rankingTabs(settings, period, page, back, true))
	}
	kb = append(kb, []InlineButton{h.backButton(settings.Locale, back)})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: kb})
}

func (h *UpdateHandler) oddsMenuRows(ctx context.Context, settings chat.Settings) [][]InlineButton {
	if _, ok := h.Odds.(oddsPeriodReader); !ok {
		return nil
	}
	rows := [][]InlineButton{{button(h.Texts.Get("odds.contests", settings.Locale), "rank:open:0")}}
	policy, err := h.oddsRankingPolicy(ctx, settings.ChatID)
	if err == nil && policy.ShowOdds() {
		rows = append(rows, []InlineButton{button(h.Texts.Get("odds.full", settings.Locale), oddsBoardRoute(scoring.AllTime(), 0, "g:stats"))})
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
