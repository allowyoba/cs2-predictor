package telegram

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func (h *UpdateHandler) activityView(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode) error {
	if target.chatID.Value != user.Value || !h.isRootTeamMatchOperator(user) {
		return chat.ErrAccessDenied
	}
	keys := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("host.refresh", locale), "ops:activity")},
		{h.backButton(locale, "ops:home")},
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

func (h *UpdateHandler) recordNavigation(observation *common.Navigation, surface, data string, err error) {
	recorder, ok := h.Metrics.(interface{ RecordNavigation(string, string, string) })
	if !ok {
		return
	}
	recorder.RecordNavigation(surface, navigationSection(data), navigationResult(observation, err))
}

func navigationResult(observation *common.Navigation, err error) string {
	var invalid *validationError
	switch {
	case errors.Is(err, chat.ErrAccessDenied):
		return "denied"
	case errors.Is(err, common.ErrInvalidMenuAction), errors.As(err, &invalid):
		return "invalid"
	case err != nil:
		return "error"
	default:
		return observation.Result()
	}
}

func markMenuFailure(ctx context.Context, err error) {
	switch navigationResult(nil, err) {
	case "denied":
		common.DenyNavigation(ctx)
	case "invalid":
		common.InvalidateNavigation(ctx)
	}
}

var navigationAreas = map[string]string{
	"lines": "odds", "cup": "season", "vs": "duel",
	"bulk": "settings", "cfg": "settings", "admin": "manage", "ask": "survey",
	"access": "manage", "mf": "manage", "rank": "stats", "fl": "manage", "tour": "events", "fav": "team", "prefs": "notify", "ops": "hub",
}

func navigationSection(data string) string {
	if strings.HasPrefix(data, "cfg:survey:") {
		return "survey"
	}
	area, rest, _ := strings.Cut(data, ":")
	if section, ok := navigationAreas[area]; ok {
		return section
	}
	if area == "d" || area == "g" {
		return dashboardSection(rest)
	}
	if area == "me" || area == "pstats" {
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

func dashboardSection(rest string) string {
	sub, _, _ := strings.Cut(rest, ":")
	switch sub {
	case "matches":
		return "schedule"
	case "events", "settings", "results":
		return sub
	case "stats", "rank", "odds":
		return "stats"
	case "predictions":
		return "day"
	case "profile":
		return "player"
	default:
		return "menu"
	}
}
