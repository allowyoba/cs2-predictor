package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

func majorFinalEligible(event *competition.Event) bool {
	if event == nil || (event.Game != competition.GameCS2 && event.Game != competition.GameDota2) {
		return false
	}
	name := strings.FieldsFunc(strings.ToLower(event.Name), func(r rune) bool {
		return !unicode.IsLetter(r)
	})

	for _, word := range name {
		switch word {
		case "qualifier", "qualifiers", "qualification", "qualifications", "qualifying", "rmr", "квалификация", "квалификации", "отборочные":
			return false
		}
	}
	return true
}

func (h *UpdateHandler) finalStageWindow(ctx context.Context, id common.EventID) (scoring.FinalStageWindow, error) {
	store, ok := h.Chats.(scoring.FinalStageCatalog)
	if !ok {
		return scoring.FinalStageWindow{}, nil
	}
	return store.FinalStageWindow(ctx, id)
}

func (h *UpdateHandler) majorFinalEnabled(ctx context.Context, chatID common.ChatID, eventID common.EventID) (bool, error) {
	store, ok := h.Chats.(scoring.MajorFinalStore)
	if !ok {
		return false, nil
	}
	return store.MajorFinalEnabled(ctx, chatID, eventID)
}

func routeMajorFinalBoard(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	eventID, page, back, err := parseMajorBoard(data)
	if err != nil {
		return false, err
	}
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
		viewer := common.UserID{}
		if target.chatID.Value > 0 {
			viewer.Value = cb.From.ID
		}
		body = leaderboardRows(visible, viewer, true)
		if viewer.Value > 0 {
			for i, row := range rows {
				if row.UserID == viewer && (i < start || i >= start+len(visible)) {
					body += "\n\n" + leaderboardRows(rows[i:i+1], viewer, true)
					break
				}
			}
		}
	}
	keyboard := [][]InlineButton{}
	pages := max(1, (len(rows)+leaderboardPageSize-1)/leaderboardPageSize)
	if nav := paginationRow(page, pages, fmt.Sprintf("%d / %d", page+1, pages), func(n int) string { return majorBoardRoute(back, n) }); nav != nil {
		keyboard = append(keyboard, nav)
	}
	keyboard = append(keyboard, []InlineButton{h.backButton(settings.Locale, back)})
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

func (h *UpdateHandler) majorEventButtons(ctx context.Context, settings chat.Settings, event *competition.Event, controls panelControls, detail string, page int) ([][]InlineButton, error) {
	if !majorFinalEligible(event) {
		return nil, nil
	}
	on, err := h.majorFinalEnabled(ctx, settings.ChatID, event.ID)
	if err != nil {
		return nil, err
	}
	var rows [][]InlineButton
	if on {
		rows = append(rows, []InlineButton{button(h.Texts.Get("major.final", settings.Locale), majorBoardRoute(detail, 0))})
		if controls.stats {
			rows = append(rows, []InlineButton{button(h.Texts.Get("major.diagnostics", settings.Locale), (majorAction{event.ID, page, "d"}).route("d"))})
		}
	}
	if !controls.events || !event.IsSubscribable(h.Clock.Now()) {
		return rows, nil
	}
	if _, supported := h.Chats.(scoring.MajorFinalStore); !supported {
		return rows, nil
	}
	if !on {
		window, err := h.finalStageWindow(ctx, event.ID)
		if err != nil || !window.Deadline.After(h.Clock.Now()) {
			return rows, err
		}
	}
	change := majorAction{event.ID, page, ternary(on, "off", "on")}
	rows = append(rows, h.switchRow(settings.Locale, "major.setting", change.route("p"), on))
	if store, ok := h.Chats.(scoring.MajorFinalFormatStore); ok && on {
		layout, err := store.MajorFinalLayout(ctx, settings.ChatID, event.ID)
		if err != nil {
			return nil, err
		}
		for _, choice := range []string{"0", "1", "2"} {
			action := majorAction{event.ID, page, choice}
			rows = append(rows, h.switchRow(settings.Locale, majorChoices[choice], action.route("p"), strconv.Itoa(int(layout)) == choice))
		}
	}
	return rows, nil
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
	action, err := parseMajorAction(data)
	if err != nil {
		return false, newValidationError("invalid event id")
	}
	store, ok := h.Chats.(scoring.MajorFinalStore)
	if !ok {
		return false, chat.ErrAccessDenied
	}
	eventID := action.event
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
	return false, h.respond(ctx, target, managedScreenContext(target, settings, text), h.statsExit(settings.Locale, tournamentDetailsRoute(eventID, true, action.page)))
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
