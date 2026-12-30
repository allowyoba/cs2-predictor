package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func (h *UpdateHandler) progressionRepo() (scoring.ProgressionRepository, error) {
	repo, ok := h.Scoring.(scoring.ProgressionRepository)
	if !ok {
		return nil, fmt.Errorf("scoring repository does not support rating charts")
	}
	return repo, nil
}

func chartRoute(board string, rank bool) string {
	return strings.Replace(board, "rank:p:", ternary(rank, "rank:r:", "rank:c:"), 1)
}

func (h *UpdateHandler) sendRankingChart(ctx context.Context, target replyTarget, settings chat.Settings, period scoring.StatsPeriod, viewer common.UserID, rank bool, back string) error {
	repo, err := h.progressionRepo()
	if err != nil {
		return err
	}
	points, err := repo.PointsProgression(ctx, settings.ChatID, period)
	if err != nil {
		return err
	}

	var subject *common.UserID
	if target.chatID != settings.ChatID {
		subject = &viewer
	}

	periodName, err := h.periodName(ctx, settings, period)
	if err != nil {
		return err
	}
	periodName += h.statsGameSuffix(settings, period)
	titleKey, yKey, draw := "chart.title", "chart.y_label", buildProgressionChart
	if rank {
		titleKey, yKey, draw = "chart.rank_title", "chart.rank_y_label", buildRankChart
	}
	if subject != nil {
		titleKey += "_mine"
	}
	title := h.Texts.Get(titleKey, settings.Locale, periodName)
	img, err := draw(points, title, h.Texts.Get("chart.x_label", settings.Locale), h.Texts.Get(yKey, settings.Locale), subject)
	if errors.Is(err, errEmptyChart) {
		return h.respond(ctx, target, h.Texts.Get("chart.empty", settings.Locale), h.statsExit(settings.Locale, back))
	}
	if err != nil {
		return err
	}
	return h.publishChart(ctx, target, img)
}

func (h *UpdateHandler) publishChart(ctx context.Context, target replyTarget, img []byte) error {
	if target.chatID.Value < 0 {
		// Publication is a group post even when the statistics menu is private to the viewer.
		ctx = context.WithValue(ctx, presentationKey{}, (*presentation)(nil))
	}
	return h.Client.SendPhoto(ctx, target.chatID.Value, "chart.png", img, "", target.topicID)
}
