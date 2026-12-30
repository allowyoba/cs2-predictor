package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type statsOrderKey struct{}
type statsSampleKey struct{}
type statsFiltersKey struct{}

func sampleFilter(ctx context.Context) bool { on, _ := ctx.Value(statsSampleKey{}).(bool); return on }
func sampleCallback(data string, on bool) string {
	if !on {
		return data
	}
	plain, order := splitOrder(data)
	token := orderToken(order)
	if token == "" {
		token = "sp"
	}
	return plain + ":" + token + "2"
}
func hasSample(data string) bool {
	for _, suffix := range []string{":sp2", ":sa2", ":sm2", ":sn2"} {
		if strings.HasSuffix(data, suffix) {
			return true
		}
	}
	return false
}

func statsOrder(ctx context.Context) scoring.StandingOrder {
	order, _ := ctx.Value(statsOrderKey{}).(scoring.StandingOrder)
	if order == "" {
		return scoring.OrderPoints
	}
	return order
}
func orderToken(order scoring.StandingOrder) string {
	switch order {
	case scoring.OrderAccuracy:
		return "sa"
	case scoring.OrderMedals:
		return "sm"
	case scoring.OrderPredictions:
		return "sn"
	default:
		return ""
	}
}
func appendOrder(data string, order scoring.StandingOrder) string {
	if token := orderToken(order); token != "" {
		return data + ":" + token
	}
	return data
}
func splitOrder(data string) (string, scoring.StandingOrder) {
	i := strings.LastIndex(data, ":")
	if i < 0 {
		return data, scoring.OrderPoints
	}
	for _, order := range []scoring.StandingOrder{scoring.OrderAccuracy, scoring.OrderMedals, scoring.OrderPredictions} {
		if strings.TrimSuffix(data[i+1:], "2") == orderToken(order) {
			return data[:i], order
		}
	}
	if strings.HasSuffix(data, ":sp2") {
		return strings.TrimSuffix(data, ":sp2"), scoring.OrderPoints
	}
	return data, scoring.OrderPoints
}
func orderLabel(order scoring.StandingOrder) string { return "stats.sort." + string(order) }
func (h *UpdateHandler) orderRows(settingsLocale common.LocaleCode, callback func(scoring.StandingOrder) string, selected scoring.StandingOrder) [][]InlineButton {
	orders := []scoring.StandingOrder{scoring.OrderPoints, scoring.OrderAccuracy, scoring.OrderMedals, scoring.OrderPredictions}
	rows := [][]InlineButton{{}, {}}
	for i, order := range orders {
		rows[i/2] = append(rows[i/2], button(statsFilterLabel(selected == order, h.Texts.Get(orderLabel(order), settingsLocale)), callback(order)))
	}
	return rows
}
func sortedLeaderboardTable(texts *Texts, locale common.LocaleCode, rows []scoring.UserStanding, viewer common.UserID, order scoring.StandingOrder) any {
	if order == scoring.OrderPoints {
		return leaderboardTable(texts, locale, rows, viewer)
	}
	cells := make([][]string, 0, len(rows))
	comparisons := make([]*common.AIComparison, 0, len(rows))
	for _, s := range rows {
		comparisons = append(comparisons, s.AI)
		name := s.DisplayName
		if s.UserID == viewer {
			name += " · 👤"
		}
		metric := ""
		switch order {
		case scoring.OrderAccuracy:
			metric = fmt.Sprintf("%d%% · %d/%d", s.AccuracyPercent(), s.CorrectPredictions, s.Predictions)
		case scoring.OrderMedals:
			metric = strconv.Itoa(s.GoldMedals+s.SilverMedals+s.BronzeMedals) + " · " + medalSummary(s)
		case scoring.OrderPredictions:
			metric = strconv.Itoa(s.Predictions)
		}
		cells = append(cells, []string{strconv.Itoa(s.Rank), name, metric, strconv.Itoa(s.Points), tableBreakdown(s.ExactPredictions, s.CorrectPredictions, s.Predictions)})
	}
	return aiStandingTable(texts, locale, []string{texts.Get("stats.position", locale), texts.Get("rich.participant", locale), texts.Get(orderLabel(order), locale), texts.Get("rich.points", locale), "🎯 / ✅ / ❌"}, cells, comparisons)
}
