package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

func (h *UpdateHandler) activityView(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode) error {
	if target.chatID.Value != user.Value || !h.isRootTeamMatchOperator(user) {
		return chat.ErrAccessDenied
	}
	keys := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("host.refresh", locale), "hub:activity")},
		{h.backButton(locale, "hub:system")},
	}}
	if h.Activity != nil {
		if stats, ok := h.Activity.Activity(); ok && h.Clock.Now().Sub(stats.At) <= time.Hour {
			return h.respond(ctx, target, h.activityText(stats, locale), keys)
		}
	}
	return h.respond(ctx, target, h.Texts.Get("activity.wait", locale), keys)
}

func (h *UpdateHandler) activityText(stats scoring.Activity, locale common.LocaleCode) string {
	lines := []string{bold(h.Texts.Get("activity.title", locale)) + " · " + stats.At.UTC().Format("02.01 15:04 UTC"), h.Texts.Get("activity.legend", locale)}
	for _, w := range stats.Windows {
		ratio := "—"
		if w.Players > 0 {
			ratio = fmt.Sprintf("%.1f", w.PerPlayer())
			if locale.Language() == "ru" {
				ratio = strings.ReplaceAll(ratio, ".", ",")
			}
		}
		lines = append(lines, "", bold(h.Texts.Get("activity.days", locale, w.Days)),
			h.Texts.Get("activity.players", locale, w.Players, w.First, w.Predictions, ratio),
			h.Texts.Get("activity.closed", locale, w.Settled, w.Closed, w.OptIns, w.OptOuts))
	}
	lines = append(lines, "", bold(h.Texts.Get("activity.retention", locale)))
	for _, w := range stats.Windows {
		result := "—"
		if w.Eligible > 0 {
			result = fmt.Sprintf("%d / %d · %.0f%%", w.Returned, w.Eligible, 100*float64(w.Returned)/float64(w.Eligible))
		}
		lines = append(lines, fmt.Sprintf("D%d · %s", w.Days, result))
	}
	lines = append(lines, "", h.Texts.Get("activity.reminders", locale, stats.Answered, stats.Reminders))
	return strings.Join(lines, "\n")
}

func (h *UpdateHandler) recordNavigation(surface, data string, err error) {
	recorder, ok := h.Metrics.(interface{ RecordNavigation(string, string, string) })
	if !ok || data == "noop" {
		return
	}
	result := "ok"
	var invalid *validationError
	switch {
	case errors.Is(err, chat.ErrAccessDenied):
		result = "denied"
	case errors.As(err, &invalid):
		result = "invalid"
	case err != nil:
		result = "error"
	}
	recorder.RecordNavigation(surface, navigationSection(data), result)
}

func navigationSection(data string) string {
	area, rest, _ := strings.Cut(data, ":")
	if area == "pstats" {
		sub, _, _ := strings.Cut(rest, ":")
		switch sub {
		case "reminder", "day", "insights", "achievements", "settings", "results", "bets":
			return sub
		default:
			return "player"
		}
	}
	switch area {
	case "season", "duel", "team", "stats", "schedule", "events", "settings", "odds", "menu", "notify", "hub", "manage", "survey", "miniapp", "help", "invite":
		return area
	default:
		return "other"
	}
}
