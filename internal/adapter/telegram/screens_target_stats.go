package telegram

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func followKindToken(kind subscription.TargetKind) string {
	if kind == subscription.TargetPlayer {
		return "P"
	}
	return "T"
}

type followBoard struct {
	followSelection
	managed bool
}

func (b followBoard) data(year, page int) string {
	source := "g"
	if b.managed {
		source = ternary(b.browse, "v", "i") + strconv.FormatInt(int64(b.page), 36)
	}
	return fmt.Sprintf("rank:f:%s:%s:%d:%s:%s", followKindToken(b.kind), base64.RawURLEncoding.EncodeToString(b.id[:]), year, strconv.FormatInt(int64(page), 36), source)
}

func (b followBoard) back() string {
	if b.managed {
		return b.route(ternary(b.browse, "v", "i"))
	}
	return "rank:follows"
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
				continue
			}
			id, err := uuid.Parse(sub.TargetID)
			if err != nil || id == uuid.Nil {
				continue
			}
			board := followBoard{followSelection: followSelection{kind: sub.Kind, id: id}}
			prefix := "👥 "
			if sub.Kind == subscription.TargetPlayer {
				prefix = "👤 "
			}
			rows = append(rows, []InlineButton{button(prefix+truncate(name, 40), board.data(year, 0))})
		}
	}
	body := h.Texts.Get("follow.stats_title", settings.Locale)
	if len(rows) == 0 {
		body += "\n\n" + h.Texts.Get("targets.empty", settings.Locale)
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "g:stats")})
	return h.respond(ctx, target, managedScreenContext(target, settings, body), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) followYearStats(ctx context.Context, target replyTarget, settings chat.Settings, board followBoard, year, page int, viewer common.UserID) error {
	kind, id := board.kind, board.id.String()
	currentYear := h.Clock.Now().In(chat.ZoneOrDefault(settings.Timezone)).Year()
	if year < 2000 || year > currentYear {
		return newValidationError("invalid year")
	}
	name := ""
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
	if name == "" {
		return h.refuse(ctx, target, settings.Locale, board.back())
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
	if nav := paginationRow(page, pages, fmt.Sprintf("%d / %d", page+1, pages), func(p int) string { return board.data(year, p) }); nav != nil {
		rows = append(rows, nav)
	}
	var years []InlineButton
	if year > 2000 {
		years = append(years, button("‹ "+strconv.Itoa(year-1), board.data(year-1, 0)))
	}
	if year < currentYear {
		years = append(years, button(strconv.Itoa(year+1)+" ›", board.data(year+1, 0)))
	}
	rows = append(rows, years, []InlineButton{h.backButton(settings.Locale, board.back())})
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

func (board *followBoard) parseOrigin(source string) error {
	invalid := newValidationError("invalid ranking origin")
	if source != "g" {
		if len(source) < 2 || (source[0] != 'v' && source[0] != 'i') {
			return invalid
		}
		origin, err := strconv.ParseUint(source[1:], 36, 20)
		if err != nil {
			return invalid
		}
		board.managed = true
		board.browse = source[0] == 'v'
		board.page = int(origin)
	}
	return nil
}
func parseFollowBoard(data string) (followBoard, int, int, error) {
	var board followBoard
	invalid := newValidationError("invalid follow statistics")
	parts := strings.Split(data, ":")
	if len(parts) != 7 || parts[0] != "rank" || parts[1] != "f" {
		return board, 0, 0, invalid
	}
	switch parts[2] {
	case "T":
		board.kind = subscription.TargetTeam
	case "P":
		board.kind = subscription.TargetPlayer
	default:
		return board, 0, 0, invalid
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(parts[3])
	if err != nil || len(raw) != 16 {
		return board, 0, 0, invalid
	}
	board.id = uuid.UUID(raw)
	year, err := strconv.Atoi(parts[4])
	if board.id == uuid.Nil || err != nil || len(parts[4]) != 4 {
		return board, 0, 0, invalid
	}
	page, err := strconv.ParseUint(parts[5], 36, 20)
	if err != nil {
		return board, 0, 0, invalid
	}
	if err := board.parseOrigin(parts[6]); err != nil {
		return board, 0, 0, err
	}
	return board, year, int(page), nil
}

func (h *UpdateHandler) routeFollowYear(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	board, year, page, err := parseFollowBoard(data)
	if err != nil {
		return false, err
	}
	if board.managed {
		if h.Authorization == nil {
			return false, chat.ErrAccessDenied
		}
		if cb.Message == nil || cb.Message.Chat.Type != "private" || cb.Message.Chat.ID != cb.From.ID {
			return false, newValidationError("private menu required")
		}
		if err := h.requirePermission(ctx, settings.ChatID, common.UserID{Value: cb.From.ID}, chat.PermissionManageMatches); err != nil {
			return false, err
		}
	} else if err := guardGroupMember(h, ctx, settings.ChatID, common.UserID{Value: cb.From.ID}); err != nil {
		return false, err
	}
	return false, h.followYearStats(ctx, target, settings, board, year, page, common.UserID{Value: cb.From.ID})
}
