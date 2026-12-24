package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
)

func majorFinalEligible(event *competition.Event) bool {
	if event == nil || event.Game != competition.GameCS2 {
		return false
	}
	name := strings.FieldsFunc(strings.ToLower(event.Name), func(r rune) bool {
		return r < 'a' || r > 'z'
	})
	major := false
	for _, word := range name {
		switch word {
		case "major":
			major = true
		case "qualifier", "qualifiers", "rmr", "minor":
			return false
		}
	}
	return major
}

func (h *UpdateHandler) majorFinalEnabled(ctx context.Context, chatID common.ChatID, eventID common.EventID) (bool, error) {
	store, ok := h.Chats.(scoring.MajorFinalStore)
	if !ok {
		return false, nil
	}
	return store.MajorFinalEnabled(ctx, chatID, eventID)
}

func routeMajorFinalSetting(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	rawID, value, ok := strings.Cut(strings.TrimPrefix(data, "major:set:"), ":")
	id, err := uuid.Parse(rawID)
	if err != nil || !ok || (value != "0" && value != "1") {
		return false, newValidationError("invalid major setting")
	}
	eventID := common.EventID{Value: id}
	event, err := h.subscribedEvent(ctx, settings.ChatID, eventID)
	if err != nil {
		return false, err
	}
	store, supported := h.Chats.(scoring.MajorFinalStore)
	if !supported || !majorFinalEligible(event) || !event.IsSubscribable(h.Clock.Now()) {
		return false, newValidationError("major setting unavailable")
	}
	if err := store.SetMajorFinalEnabled(ctx, settings.ChatID, eventID, value == "1"); err != nil {
		return false, err
	}
	return false, h.eventDetails(ctx, target, settings, eventID, cb.Message.Chat.Type == "private")
}

func routeMajorFinalFormat(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	rawID, value, ok := strings.Cut(strings.TrimPrefix(data, "major:full:"), ":")
	id, err := uuid.Parse(rawID)
	if err != nil || !ok || (value != "0" && value != "1" && value != "2") {
		return false, newValidationError("invalid major format setting")
	}
	store, ok := h.Chats.(scoring.MajorFinalFormatStore)
	if !ok {
		return false, newValidationError("major format setting unavailable")
	}
	eventID := common.EventID{Value: id}
	layout, _ := strconv.Atoi(value)
	if updated, err := store.SetMajorFinalLayout(ctx, settings.ChatID, eventID, scoring.MajorFinalLayout(layout)); err != nil {
		return false, err
	} else if !updated {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	return false, h.eventDetails(ctx, target, settings, eventID, cb.Message.Chat.Type == "private")
}

func majorFinalCallback(id common.EventID, page int) string {
	return fmt.Sprintf("major:board:%s:%d", compactUUID(id.Value), page)
}

func routeMajorFinalBoard(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	rawID, rawPage, _ := strings.Cut(strings.TrimPrefix(data, "major:board:"), ":")
	id, idErr := uuid.Parse(rawID)
	page, pageErr := strconv.Atoi(rawPage)
	if idErr != nil || pageErr != nil || page < 0 {
		return false, newValidationError("invalid major board")
	}
	eventID := common.EventID{Value: id}
	on, err := h.majorFinalEnabled(ctx, settings.ChatID, eventID)
	if err != nil {
		return false, err
	}
	if !on {
		return false, chat.ErrAccessDenied
	}
	rows, err := h.Scoring.Leaderboard(ctx, settings.ChatID, scoring.ForMajorFinal(eventID))
	if err != nil {
		return false, err
	}
	page = min(page, max(0, (len(rows)-1)/leaderboardPageSize))
	start := page * leaderboardPageSize
	visible := rows[start:min(len(rows), start+leaderboardPageSize)]
	title := h.Texts.Get("major.final", settings.Locale)
	body := h.Texts.Get("stats.empty", settings.Locale)
	if len(visible) > 0 {
		body = leaderboardRows(visible, common.UserID{Value: cb.From.ID}, false)
	}
	keyboard := [][]InlineButton{}
	if page > 0 {
		keyboard = append(keyboard, []InlineButton{button("‹", majorFinalCallback(eventID, page-1))})
	}
	if start+len(visible) < len(rows) {
		keyboard = append(keyboard, []InlineButton{button("›", majorFinalCallback(eventID, page+1))})
	}
	keyboard = append(keyboard, []InlineButton{h.backButton(settings.Locale, cbStatsEvent(eventID))})
	text := managedScreenContext(target, settings, bold(title)+"\n\n"+body)
	return false, h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: keyboard})
}

func personalEventStatsURL(username string, chatID int64, eventID string) string {
	id, err := uuid.Parse(eventID)
	if err != nil || username == "" {
		return ""
	}
	return fmt.Sprintf("https://t.me/%s?start=%s%s_%s", username, personalStatsDeepLinkPrefix, strconv.FormatInt(chatID, 36), compactUUID(id))
}

func (h *UpdateHandler) majorEventButtons(ctx context.Context, settings chat.Settings, event *competition.Event, controls panelControls) ([][]InlineButton, error) {
	if !majorFinalEligible(event) {
		return nil, nil
	}
	on, err := h.majorFinalEnabled(ctx, settings.ChatID, event.ID)
	if err != nil {
		return nil, err
	}
	var rows [][]InlineButton
	if on {
		rows = append(rows, []InlineButton{button(h.Texts.Get("major.final", settings.Locale), majorFinalCallback(event.ID, 0))})
		if controls.stats {
			rows = append(rows, []InlineButton{button(h.Texts.Get("major.diagnostics", settings.Locale), "major:diag:"+compactUUID(event.ID.Value))})
		}
		if store, ok := h.Chats.(scoring.MajorFinalFormatStore); ok && controls.events {
			layout, err := store.MajorFinalLayout(ctx, settings.ChatID, event.ID)
			if err != nil {
				return nil, err
			}
			rows = append(rows, h.majorLayoutButton(settings.Locale, event.ID, layout, scoring.MajorFinalFull, "major.full_lists"))
			rows = append(rows, h.majorLayoutButton(settings.Locale, event.ID, layout, scoring.MajorFinalFocus, "major.final_focus"))
		}
	}
	if _, supported := h.Chats.(scoring.MajorFinalStore); supported && controls.events && event.IsSubscribable(h.Clock.Now()) {
		value := "1"
		if on {
			value = "0"
		}
		rows = append(rows, h.switchRow(settings.Locale, "major.setting", "major:set:"+compactUUID(event.ID.Value)+":"+value, on))
	}
	return rows, nil
}

func (h *UpdateHandler) majorLayoutButton(locale common.LocaleCode, id common.EventID, current, choice scoring.MajorFinalLayout, key string) []InlineButton {
	on := current == choice
	if on {
		choice = scoring.MajorFinalCompact
	}
	return h.switchRow(locale, key, fmt.Sprintf("major:full:%s:%d", compactUUID(id.Value), choice), on)
}

func (h *UpdateHandler) personalMajorFinalLine(ctx context.Context, settings chat.Settings, eventID common.EventID, userID int64) (string, error) {
	rows, err := h.Scoring.Leaderboard(ctx, settings.ChatID, scoring.ForMajorFinal(eventID))
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if row.UserID.Value == userID {
			return h.Texts.Get("stats.you", settings.Locale, row.Rank, row.Points, "", statsBreakdown(row.ExactPredictions, row.CorrectPredictions, row.Predictions)), nil
		}
	}
	return h.Texts.Get("stats.empty", settings.Locale), nil
}

func (h *UpdateHandler) finalMVPAchievementLines(ctx context.Context, userID common.UserID, locale common.LocaleCode) ([]string, error) {
	store, ok := h.Chats.(scoring.MajorFinalStore)
	if !ok {
		return nil, nil
	}
	awards, err := store.FinalMVPs(ctx, userID)
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(awards))
	for _, award := range awards {
		lines = append(lines, h.Texts.Get("major.mvp_profile", locale, escapeHTML(award.EventName), escapeHTML(award.ChatTitle)))
	}
	return lines, nil
}

func routeMajorFinalDiagnostics(h *UpdateHandler, ctx context.Context, _ *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	id, err := uuid.Parse(strings.TrimPrefix(data, "major:diag:"))
	if err != nil {
		return false, newValidationError("invalid event id")
	}
	store, ok := h.Chats.(scoring.MajorFinalStore)
	if !ok {
		return false, chat.ErrAccessDenied
	}
	eventID := common.EventID{Value: id}
	on, err := store.MajorFinalEnabled(ctx, settings.ChatID, eventID)
	if err != nil {
		return false, err
	}
	if !on {
		return false, chat.ErrAccessDenied
	}
	blockers, err := store.MajorFinalBlockers(ctx, settings.ChatID, eventID)
	if err != nil {
		return false, err
	}
	text := h.majorDiagnosticsText(settings, blockers)
	if len(blockers) == 0 {
		ready, err := store.MajorFinalReady(ctx, settings.ChatID, eventID)
		if err != nil {
			return false, err
		}
		key := "major.diagnostics_waiting"
		if ready {
			key = "major.diagnostics_clear"
		}
		text += "\n\n" + h.Texts.Get(key, settings.Locale)
	}
	return false, h.respond(ctx, target, managedScreenContext(target, settings, text), h.statsExit(settings.Locale, cbEventView(eventID)))
}

func (h *UpdateHandler) majorDiagnosticsText(settings chat.Settings, blockers []scoring.MajorFinalBlocker) string {
	lines := []string{bold(h.Texts.Get("major.diagnostics", settings.Locale))}
	for _, blocker := range blockers {
		match := escapeHTML(truncate(blocker.Match, 40))
		if blocker.Unmapped {
			stage := escapeHTML(truncate(blocker.Stage, 50))
			if stage == "" {
				stage = "—"
			}
			lines = append(lines, h.Texts.Get("major.diagnostics_stage", settings.Locale, match, stage))
			continue
		}
		if link := common.TelegramMessageURL(settings.ChatID.Value, blocker.PollMessageID, blocker.TopicID); link != "" {
			match = fmt.Sprintf("<a href=%q>%s</a>", link, match)
		}
		lines = append(lines, h.Texts.Get("major.diagnostics_poll", settings.Locale, match))
	}
	return strings.Join(lines, "\n")
}
