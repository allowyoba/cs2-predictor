package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
	"strconv"
	"strings"
)

type OddsStore interface {
	prediction.OddsSettings
	scoring.OddsLeaderboard
}

func (h *UpdateHandler) oddsSettings(ctx context.Context, target replyTarget, settings chat.Settings) error {
	if h.Odds == nil {
		return nil
	}
	enabled, err := h.Odds.OddsEnabled(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	state := h.Texts.Get("odds.off", settings.Locale)
	if enabled {
		state = h.Texts.Get("odds.on", settings.Locale)
	}
	text := h.Texts.Get("odds.settings", settings.Locale, state)
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{button(h.Texts.Get("odds.toggle", settings.Locale), "settings:odds:toggle")}, {h.backButton(settings.Locale, "menu:settings")}}}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &kb)
}
func (h *UpdateHandler) toggleOdds(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings) (bool, error) {
	if h.Odds == nil {
		return false, nil
	}
	enabled, err := h.Odds.OddsEnabled(ctx, settings.ChatID)
	if err != nil {
		return false, err
	}
	if err := h.Odds.SetOddsEnabled(ctx, settings.ChatID, !enabled); err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "odds", ternary(!enabled, "on", "off"))
	return false, h.oddsSettings(ctx, target, settings)
}
func (h *UpdateHandler) oddsBoard(ctx context.Context, target replyTarget, settings chat.Settings, data string) error {
	if h.Odds == nil {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(data, "stats:odds:"), ":")
	id, err := uuid.Parse(parts[0])
	if err != nil {
		return newValidationError("invalid event id")
	}
	event := common.EventID{Value: id}
	standings, err := h.Odds.OddsLeaderboard(ctx, settings.ChatID, event)
	if err != nil {
		return err
	}
	page := 0
	if len(parts) > 1 {
		page, _ = strconv.Atoi(parts[1])
	}
	totalPages := max(1, (len(standings)+leaderboardPageSize-1)/leaderboardPageSize)
	page = max(0, min(page, totalPages-1))
	start := page * leaderboardPageSize
	end := min(start+leaderboardPageSize, len(standings))
	body := h.Texts.Get("stats.empty", settings.Locale)
	if end > start {
		body = leaderboardRows(standings[start:end], common.UserID{}, true)
	}
	text := h.Texts.Get("odds.title", settings.Locale) + "\n\n" + body + "\n\n" + h.Texts.Get("odds.rules", settings.Locale)
	rows := [][]InlineButton{}
	if nav := paginationRow(page, totalPages, h.Texts.Get("stats.page", settings.Locale, page+1, totalPages), func(p int) string {
		return "stats:odds:" + strings.ReplaceAll(id.String(), "-", "") + ":" + strconv.Itoa(p)
	}); nav != nil {
		rows = append(rows, nav)
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "stats:event:"+id.String())})
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}
