package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"fmt"
	"github.com/google/uuid"
	"strings"
)

func chatOddsPolicy(ctx context.Context, chats chat.Repository, id int64) (prediction.OddsPolicy, error) {
	if store, ok := chats.(prediction.OddsPolicyStore); ok {
		return store.OddsPolicy(ctx, common.ChatID{Value: id})
	}
	return prediction.DefaultOddsPolicy(), nil
}
func oddsNotificationRows(rows []scoring.UserStanding) []common.StandingNotification {
	out := make([]common.StandingNotification, 0, len(rows))
	for _, r := range rows {
		out = append(out, common.StandingNotification{UserID: r.UserID.Value, DisplayName: r.DisplayName, Rank: r.Rank, Points: r.Points, Predictions: r.Predictions, ExactPredictions: r.ExactPredictions, CorrectPredictions: r.ExactPredictions})
	}
	return out
}
func (p *MatchResultPublisher) resultOdds(ctx context.Context, n *common.MatchResultNotification) ([]scoring.UserStanding, bool, error) {
	policy, err := chatOddsPolicy(ctx, p.chats, n.ChatID)
	if err != nil {
		return nil, false, err
	}
	if !policy.ShowOdds() {
		return nil, false, nil
	}
	reader, ok := p.chats.(oddsPeriodReader)
	if !ok {
		return nil, false, nil
	}
	event, err := uuid.Parse(n.EventID)
	if err != nil {
		return nil, false, nil
	}
	rows, err := reader.OddsLeaderboardPeriod(ctx, common.ChatID{Value: n.ChatID}, scoring.ForEvent(common.EventID{Value: event}))
	if err != nil {
		return nil, false, err
	}
	if !policy.ShowStandard() && !n.MajorFinal {
		n.Standings = oddsNotificationRows(rows)
		n.AIBenchmark = nil
		return nil, true, nil
	}
	limit := 5
	if settings, err := deliveryChat(ctx, p.chats, common.ChatID{Value: n.ChatID}); err != nil {
		return nil, false, err
	} else if settings != nil && settings.ResultLeaderboardSize != 0 {
		limit = settings.ResultLeaderboardSize
	}
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, false, nil
}

func filterEventOdds(ctx context.Context, chats chat.Repository, n *common.EventFinishedNotification) (bool, error) {
	policy, err := chatOddsPolicy(ctx, chats, n.ChatID)
	if err != nil {
		return false, err
	}
	if !policy.ShowOdds() {
		n.OddsStandings = nil
	}
	if !policy.ShowStandard() {
		n.Standings = n.OddsStandings
		n.OddsStandings = nil
	}
	return !policy.ShowStandard(), nil
}
func resultStandingsText(n common.MatchResultNotification, texts *Texts, locale common.LocaleCode, oddsOnly bool) string {
	var lines []string
	for _, s := range n.Standings {
		movement := movementIndicator(s.Rank, s.PreviousRank, texts, locale)
		if movement != "" {
			movement = " " + italic(movement)
		}
		lines = append(lines, fmt.Sprintf("%s %s %s%s — %s",
			medalFor(s.Rank), code(escapeHTML(truncate(s.DisplayName, 24))),
			code(statsBreakdown(s.ExactPredictions, s.CorrectPredictions, s.Predictions)), movement,
			bold(resultPoints(s.Points, s.PointsDelta))))
	}
	standingsText := strings.Join(lines, "\n")
	if oddsOnly {
		converted := make([]scoring.UserStanding, 0, len(n.Standings))
		for _, r := range n.Standings {
			converted = append(converted, scoring.UserStanding{DisplayName: r.DisplayName, Rank: r.Rank, Points: r.Points, Predictions: r.Predictions, ExactPredictions: r.ExactPredictions})
		}
		standingsText = texts.Get("odds.title", locale) + "\n" + oddsRows(converted)
	}

	return standingsText
}
func appendOddsPreview(texts *Texts, locale common.LocaleCode, rows []scoring.UserStanding, blocks []any, payload map[string]any, hide bool) []any {
	if len(rows) == 0 {
		return blocks
	}
	label := texts.Get("odds.title", locale)
	preview := oddsRows(rows)
	part := label + "\n" + preview
	if hide {
		part = collapsedResultText(label, standingLines(oddsNotificationsForTelegram(rows)))
	}
	payload["text"] = stringValue(payload["text"]) + "\n\n" + part
	return append(blocks, richDetails(label, []any{richParagraph(preview)}))
}

func oddsNotificationsForTelegram(rows []scoring.UserStanding) []common.StandingNotification {
	out := make([]common.StandingNotification, 0, len(rows))
	for _, row := range rows {
		out = append(out, common.StandingNotification{DisplayName: row.DisplayName, Rank: row.Rank, Points: row.Points})
	}
	return out
}

func digestRankingSelection(ctx context.Context, chats chat.Repository, id int64, rows [][]common.DigestStanding, periods []scoring.StatsPeriod) ([][]common.DigestStanding, [][]scoring.UserStanding, bool, error) {
	policy, err := chatOddsPolicy(ctx, chats, id)
	if err != nil {
		return nil, nil, false, err
	}
	reader, ok := chats.(oddsPeriodReader)
	if !ok || !policy.ShowOdds() {
		return rows, nil, false, nil
	}
	extras := make([][]scoring.UserStanding, len(periods))
	for i, period := range periods {
		odds, err := reader.OddsLeaderboardPeriod(ctx, common.ChatID{Value: id}, period)
		if err != nil {
			return nil, nil, false, err
		}
		odds = odds[:min(5, len(odds))]
		if policy.ShowStandard() {
			extras[i] = odds
		} else {
			rows[i] = oddsDigestRows(odds)
		}
	}
	return rows, extras, !policy.ShowStandard(), nil
}
func appendDigestOdds(texts *Texts, locale common.LocaleCode, extras [][]scoring.UserStanding, labels []string, blocks []any, payload map[string]any) []any {
	for i, rows := range extras {
		if len(rows) == 0 {
			continue
		}
		title := texts.Get("odds.title", locale) + " · " + labels[i]
		payload["text"] = stringValue(payload["text"]) + "\n\n" + title + "\n" + oddsRows(rows)
		blocks = append(blocks, richDetails(title, []any{richParagraph(oddsRows(rows))}))
	}
	return blocks
}

func oddsDigestRows(rows []scoring.UserStanding) []common.DigestStanding {
	out := make([]common.DigestStanding, 0, len(rows))
	for _, r := range rows {
		accuracy := 0
		if r.Predictions > 0 {
			accuracy = r.ExactPredictions * 100 / r.Predictions
		}
		out = append(out, common.DigestStanding{DisplayName: r.DisplayName, Rank: r.Rank, Points: r.Points, Predictions: r.Predictions, Accuracy: accuracy})
	}
	return out
}

func appendRankingBlock(texts *Texts, locale common.LocaleCode, blocks []any, rows []common.StandingNotification, onlyOdds bool, benchmark ...*common.AIComparison) []any {
	if onlyOdds {
		blocks = append(blocks, richParagraph(texts.Get("odds.title", locale)))
	}
	return append(blocks, notificationTable(texts, locale, rows, benchmark...))
}
func rankingPodium(texts *Texts, locale common.LocaleCode, podium string, onlyOdds bool) string {
	if onlyOdds {
		return texts.Get("odds.title", locale) + "\n" + podium
	}
	return podium
}

func rankedBenchmark(enabled bool, b *common.AIComparison) *common.AIComparison {
	if enabled {
		return b
	}
	return nil
}
