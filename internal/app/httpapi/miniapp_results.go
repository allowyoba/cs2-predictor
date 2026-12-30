package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// The Mini App's period/chat results screen: the same question the bot's
// own "Результаты" DM menu answers (how did I do this month, this year, or
// ever, and in which chat), but with a real delta against the previous
// window and a per-chat breakdown for that same window — neither of which
// a Telegram DM message has room for.
//
// Every figure here is scoring.UserStats or scoring.UserChatStats read
// again with a different scoring.StatsPeriod; nothing is estimated, and a
// chat with no activity in the chosen window is absent from the
// list rather than shown at zero.

// periodOptionDTO is one entry the picker can choose: a month, or a bare
// year (derived from the same months). Kept in the order
// AvailableUserMonths already returns them in — most recent first.
type periodOptionDTO struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// resultsChatDTO is one chat's own record for the selected period —
// UserChatStanding narrowed to a period rather than all-time, which is why
// it isn't the same type the achievements screen uses.
type resultsChatDTO struct {
	Odds        *scoring.OddsReturn  `json:"odds,omitempty"`
	AI          *common.AIComparison `json:"ai,omitempty"`
	ID          int64                `json:"id"`
	Title       string               `json:"title"`
	Predictions int                  `json:"predictions"`
	Accuracy    int                  `json:"accuracy"`
	Points      int                  `json:"points"`
}

type resultsDTO struct {
	AIQuality *common.AIQuality `json:"ai_quality,omitempty"`
	Period    struct {
		Key   string `json:"key"`
		Label string `json:"label"`
	} `json:"period"`
	Summary summaryDTO `json:"summary"`
	// Previous is the immediately preceding window of the same length (the
	// prior month for a month, the prior year for a year), and is absent
	// for all-time — there is no window before "ever" — and for a period
	// the person had no earlier one to compare against.
	Previous *summaryDTO `json:"previous,omitempty"`
	DeltaPP  *int        `json:"delta_pp,omitempty"`
	// Chats lists the chats with activity in the selected window.
	Chats []resultsChatDTO `json:"chats"`
	// AvailablePeriods lists every month with at least one vote, most
	// recent first, plus the distinct years derived from them — the same
	// pair of granularities the bot's own period menu offers.
	AvailableMonths []periodOptionDTO `json:"available_months"`
	AvailableYears  []periodOptionDTO `json:"available_years"`
}

// resultsHandler serves GET /api/miniapp/v1/me/results?period=...&chat=...
func resultsHandler(deps MiniAppDeps) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		selected, err := scopeFrom(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		period, err := periodFrom(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		stats, comparisons, err := readCurrentResultsStats(r.Context(), deps.Stats, user.ID, selected.period(period))
		if err != nil {
			miniAppError(w, deps.Log, "statistics unavailable", err)
			return
		}

		var body resultsDTO
		if reader, ok := deps.Stats.(interface {
			AIQuality(context.Context, common.UserID, scoring.StatsPeriod) (*common.AIQuality, error)
		}); ok {
			quality, err := reader.AIQuality(r.Context(), user.ID, selected.period(period))
			if err != nil {
				deps.Log.Warn("AI quality unavailable", miniAppErrorType(err))
			} else {
				body.AIQuality = quality
			}
		}
		body.Period.Key, body.Period.Label = periodKeyAndLabel(period, user.Locale)
		if stats != nil {
			body.Summary = summaryDTO{
				Predictions: stats.Predictions, Correct: stats.CorrectPredictions,
				Exact: stats.ExactPredictions, Accuracy: stats.AccuracyPercent(),
				AI: stats.AI, Points: stats.Points, Tournaments: stats.Tournaments,
			}
		}
		if previous, ok := previousPeriod(period); ok {
			if prevStats, err := readUserStatsSummary(r.Context(), deps.Stats, user.ID, selected.period(previous)); err == nil && prevStats != nil && prevStats.Predictions > 0 {
				summary := summaryDTO{
					Predictions: prevStats.Predictions, Correct: prevStats.CorrectPredictions,
					Exact: prevStats.ExactPredictions, Accuracy: prevStats.AccuracyPercent(),
					Points: prevStats.Points, Tournaments: prevStats.Tournaments,
				}
				body.Previous = &summary
				delta := body.Summary.Accuracy - summary.Accuracy
				body.DeltaPP = &delta
			}
		}
		body.Chats = resultsChatBreakdown(r.Context(), deps, user.ID, selected, period, stats, comparisons)
		months, err := availableResultsMonths(r.Context(), deps.Stats, user.ID, selected)
		if err == nil {
			body.AvailableMonths, body.AvailableYears = availablePeriods(months, user.Locale)
		} else {
			deps.Log.Error("available months unavailable", miniAppErrorType(err))
		}
		writeJSON(w, body)
	})
}

func availableResultsMonths(ctx context.Context, stats scoring.PersonalRepository, userID common.UserID, selected scope) ([]scoring.StatsMonth, error) {
	if reader, ok := stats.(interface {
		AvailableUserMonthsForPeriod(context.Context, common.UserID, scoring.StatsPeriod) ([]scoring.StatsMonth, error)
	}); ok {
		return reader.AvailableUserMonthsForPeriod(ctx, userID, selected.period(scoring.AllTime()))
	}
	return stats.AvailableUserMonths(ctx, userID)
}

func readCurrentResultsStats(ctx context.Context, stats scoring.PersonalRepository, userID common.UserID, period scoring.StatsPeriod) (*scoring.UserStanding, common.AIComparisonsByChat, error) {
	if reader, ok := stats.(interface {
		UserAIComparisonsByChat(context.Context, common.UserID, scoring.StatsPeriod) (common.AIComparisonsByChat, error)
	}); ok {
		summary, err := readUserStatsSummary(ctx, stats, userID, period)
		if err != nil || summary == nil {
			return summary, nil, err
		}
		comparisons, err := reader.UserAIComparisonsByChat(ctx, userID, period)
		summary.AI = comparisons.Total()
		return summary, comparisons, err
	}
	summary, err := readResultsStats(ctx, stats, userID, period)
	return summary, nil, err
}

func readResultsStats(ctx context.Context, stats scoring.PersonalRepository, userID common.UserID, period scoring.StatsPeriod) (*scoring.UserStanding, error) {
	reader, ok := stats.(interface {
		userStatsSummaryReader
		UserAIComparison(context.Context, common.UserID, scoring.StatsPeriod) (*common.AIComparison, error)
	})
	if !ok {
		return stats.UserStats(ctx, userID, period)
	}
	summary, err := reader.UserStatsSummary(ctx, userID, period)
	if err != nil || summary == nil {
		return summary, err
	}
	summary.AI, err = reader.UserAIComparison(ctx, userID, period)
	return summary, err
}

// resultsChatBreakdown reads every chat the person plays in and narrows
// each to the selected period, dropping any chat with nothing in it — a
// chat is only ever shown for a window it has data in.
func resultsChatBreakdown(ctx context.Context, deps MiniAppDeps, userID common.UserID, selected scope, period scoring.StatsPeriod, stats *scoring.UserStanding, comparisons common.AIComparisonsByChat) []resultsChatDTO {
	if reader, ok := deps.Stats.(periodChatStatsReader); ok {
		return groupedResultsChats(ctx, deps, reader, userID, selected.period(period), stats, comparisons)
	}
	chats, err := deps.Stats.UserChatStats(ctx, userID)
	if err != nil {
		if deps.Log != nil {
			deps.Log.Warn("chat breakdown unavailable", miniAppErrorType(err))
		}
		return nil
	}
	out := make([]resultsChatDTO, 0, len(chats))
	for _, c := range chats {
		if !selected.keepsChat(c.ChatID) {
			continue
		}
		stats, err := deps.Stats.UserStats(ctx, userID, selected.period(period).ForChat(&c.ChatID))
		if err != nil || stats == nil || stats.Predictions == 0 {
			continue
		}
		out = append(out, resultsChatDTO{
			AI: stats.AI, ID: c.ChatID.Value, Title: c.ChatTitle,
			Predictions: stats.Predictions, Accuracy: stats.AccuracyPercent(), Points: stats.Points,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Points > out[j].Points })
	return out
}

type periodChatStatsReader interface {
	UserChatStatsForPeriod(context.Context, common.UserID, scoring.StatsPeriod) ([]scoring.UserChatStanding, error)
	UserAIComparison(context.Context, common.UserID, scoring.StatsPeriod) (*common.AIComparison, error)
}

func groupedResultsChats(ctx context.Context, deps MiniAppDeps, reader periodChatStatsReader, userID common.UserID, period scoring.StatsPeriod, stats *scoring.UserStanding, comparisons common.AIComparisonsByChat) []resultsChatDTO {
	chats, err := reader.UserChatStatsForPeriod(ctx, userID, period)
	if err != nil {
		if deps.Log != nil {
			deps.Log.Warn("chat breakdown unavailable", miniAppErrorType(err))
		}
		return nil
	}
	out := make([]resultsChatDTO, 0, len(chats))
	for _, c := range chats {
		var ai *common.AIComparison
		if comparisons != nil {
			ai = comparisons[c.ChatID]
		} else if period.ChatID != nil && stats != nil {
			ai = stats.AI
		} else {
			ai, err = reader.UserAIComparison(ctx, userID, period.ForChat(&c.ChatID))
			if err != nil {
				continue
			}
		}
		out = append(out, resultsChatDTO{Odds: scoring.VirtualReturn(c.OddsProfit, c.OddsStakes), AI: ai, ID: c.ChatID.Value, Title: c.ChatTitle,
			Predictions: c.Predictions, Accuracy: c.AccuracyPercent(), Points: c.Points})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Points > out[j].Points })
	return out
}

// previousPeriod is the immediately preceding window of the same shape.
// ok=false for all-time (nothing comes before it) and for anything that
// isn't a month or a year — this screen only ever offers those two.
func previousPeriod(p scoring.StatsPeriod) (scoring.StatsPeriod, bool) {
	switch p.Kind {
	case scoring.PeriodMonth:
		year, month := p.Year, p.Month-1
		if month < 1 {
			month = 12
			year--
		}
		return scoring.ForMonth(year, month), true
	case scoring.PeriodYear:
		return scoring.ForYear(p.Year - 1), true
	default:
		return scoring.StatsPeriod{}, false
	}
}

// periodKeyAndLabel renders the same key the client sent (round-tripped so
// the UI can tell which button is active) and a human label for the
// period's own heading.
func periodKeyAndLabel(p scoring.StatsPeriod, locale common.LocaleCode) (key, label string) {
	switch p.Kind {
	case scoring.PeriodMonth:
		return fmt.Sprintf("month:%04d-%02d", p.Year, int(p.Month)), fmt.Sprintf("%s %d", monthName(p.Month, locale), p.Year)
	case scoring.PeriodYear:
		return fmt.Sprintf("year:%d", p.Year), fmt.Sprintf("%d", p.Year)
	default:
		if locale == common.LocaleEN {
			return "all", "All time"
		}
		return "all", "За всё время"
	}
}

// availablePeriods turns the flat list of months with data into the two
// pickers the screen offers: every month, and the distinct years behind
// them, both most-recent-first (AvailableUserMonths' own order).
func availablePeriods(months []scoring.StatsMonth, locale common.LocaleCode) (byMonth, byYear []periodOptionDTO) {
	seenYear := map[int]bool{}
	byMonth = make([]periodOptionDTO, 0, len(months))
	byYear = make([]periodOptionDTO, 0)
	for _, m := range months {
		byMonth = append(byMonth, periodOptionDTO{
			Key: fmt.Sprintf("month:%04d-%02d", m.Year, int(m.Month)), Label: fmt.Sprintf("%s %d", monthName(m.Month, locale), m.Year),
		})
		if !seenYear[m.Year] {
			seenYear[m.Year] = true
			byYear = append(byYear, periodOptionDTO{Key: fmt.Sprintf("year:%d", m.Year), Label: fmt.Sprintf("%d", m.Year)})
		}
	}
	return byMonth, byYear
}

var ruMonths = [...]string{"Январь", "Февраль", "Март", "Апрель", "Май", "Июнь",
	"Июль", "Август", "Сентябрь", "Октябрь", "Ноябрь", "Декабрь"}

// monthName uses the same locale as the rest of the personal screen.
func monthName(m time.Month, locale common.LocaleCode) string {
	if m < 1 || int(m) > len(ruMonths) || locale == common.LocaleEN {
		return m.String()
	}
	return ruMonths[m-1]
}
