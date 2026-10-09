package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

func followKindToken(kind subscription.TargetKind) string {
	if kind == subscription.TargetPlayer {
		return "P"
	}
	return "T"
}
func followYearData(kind subscription.TargetKind, id string, year, page int) string {
	return fmt.Sprintf("fy:%s:%s:%d:%d", followKindToken(kind), compactUUIDString(id), year, page)
}

func (h *UpdateHandler) targetStatsMenu(ctx context.Context, target replyTarget, settings chat.Settings) error {
	rows := [][]InlineButton{}
	if h.Targets != nil {
		subs, err := h.Targets.TargetSubscriptions(ctx, settings.ChatID)
		if err != nil {
			return err
		}
		year := h.Clock.Now().In(chat.ZoneOrDefault(settings.Timezone)).Year()
		for _, sub := range subs {
			if !sub.Active {
				continue
			}
			name := sub.TargetName
			if name == "" {
				name = sub.TargetID
			}
			prefix := "👥 "
			if sub.Kind == subscription.TargetPlayer {
				prefix = "👤 "
			}
			rows = append(rows, []InlineButton{button(prefix+truncate(name, 40), followYearData(sub.Kind, sub.TargetID, year, 0))})
		}
	}
	body := h.Texts.Get("follow.stats_title", settings.Locale)
	if len(rows) == 0 {
		body += "\n\n" + h.Texts.Get("targets.empty", settings.Locale)
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "menu:stats")})
	return h.respond(ctx, target, managedScreenContext(target, settings, body), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) targetTeamStats(ctx context.Context, target replyTarget, settings chat.Settings, id string, viewer common.UserID) error {
	return h.followYearStats(ctx, target, settings, subscription.TargetTeam, id, h.Clock.Now().In(chat.ZoneOrDefault(settings.Timezone)).Year(), 0, viewer)
}

func (h *UpdateHandler) followYearStats(ctx context.Context, target replyTarget, settings chat.Settings, kind subscription.TargetKind, id string, year, page int, viewer common.UserID) error {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return newValidationError("invalid target id")
	}
	id = parsed.String()
	currentYear := h.Clock.Now().In(chat.ZoneOrDefault(settings.Timezone)).Year()
	if year < 2000 || year > currentYear {
		return newValidationError("invalid year")
	}
	name := id
	if h.Targets != nil {
		subs, err := h.Targets.TargetSubscriptions(ctx, settings.ChatID)
		if err != nil {
			return err
		}
		for _, sub := range subs {
			if sub.Kind == kind && sub.TargetID == id {
				name = sub.TargetName
				break
			}
		}
	}
	standings, err := h.Scoring.Leaderboard(ctx, settings.ChatID, scoring.ForYear(year).ForFollow(string(kind), id))
	if err != nil {
		return err
	}
	pages := max(1, (len(standings)+leaderboardPageSize-1)/leaderboardPageSize)
	page = clampPage(page, pages)
	start := page * leaderboardPageSize
	end := min(start+leaderboardPageSize, len(standings))
	text := bold(escapeHTML(name)) + " · " + strconv.Itoa(year) + "\n\n" + h.Texts.Get("follow.stats_explainer", settings.Locale)
	if len(standings) == 0 {
		text += "\n\n" + h.Texts.Get("stats.empty", settings.Locale)
	} else {
		text += "\n\n" + leaderboardRows(standings[start:end], viewer, true)
	}
	if expert := followExpert(standings); expert != nil {
		text += "\n\n" + h.Texts.Get("follow.expert", settings.Locale, escapeHTML(expert.DisplayName), expert.CorrectPredictions*100/expert.Predictions, expert.Predictions)
	} else {
		text += "\n\n" + h.Texts.Get("follow.expert_minimum", settings.Locale)
	}
	rows := [][]InlineButton{}
	if nav := paginationRow(page, pages, fmt.Sprintf("%d / %d", page+1, pages), func(p int) string { return followYearData(kind, id, year, p) }); nav != nil {
		rows = append(rows, nav)
	}
	years := []InlineButton{button("‹ "+strconv.Itoa(year-1), followYearData(kind, id, year-1, 0))}
	if year < currentYear {
		years = append(years, button(strconv.Itoa(year+1)+" ›", followYearData(kind, id, year+1, 0)))
	}
	rows = append(rows, years, []InlineButton{h.backButton(settings.Locale, "stats:teams")})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func followExpert(standings []scoring.UserStanding) *scoring.UserStanding {
	var best *scoring.UserStanding
	for i := range standings {
		candidate := &standings[i]
		if candidate.Predictions < 10 {
			continue
		}
		if best == nil || candidate.CorrectPredictions*best.Predictions > best.CorrectPredictions*candidate.Predictions || (candidate.CorrectPredictions*best.Predictions == best.CorrectPredictions*candidate.Predictions && candidate.Points > best.Points) {
			best = candidate
		}
	}
	return best
}

func (h *UpdateHandler) routeFollowYear(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	parts := strings.Split(strings.TrimPrefix(data, "fy:"), ":")
	if len(parts) != 4 {
		return false, newValidationError("invalid follow statistics")
	}
	kind := subscription.TargetTeam
	if parts[0] == "P" {
		kind = subscription.TargetPlayer
	} else if parts[0] != "T" {
		return false, newValidationError("invalid target kind")
	}
	year, err := strconv.Atoi(parts[2])
	if err != nil {
		return false, newValidationError("invalid year")
	}
	page, err := strconv.Atoi(parts[3])
	if err != nil {
		return false, newValidationError("invalid page")
	}
	return false, h.followYearStats(ctx, target, settings, kind, parts[1], year, page, common.UserID{Value: cb.From.ID})
}
