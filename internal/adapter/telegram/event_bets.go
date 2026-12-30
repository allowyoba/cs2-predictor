package telegram

import (
	"context"
	"fmt"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// eventBetsMaxRows bounds one tournament's worth of matches read for a
// single participant — generous enough for any real tournament length
// without pulling a whole career's history like UserBetsMaxRows does.
const eventBetsMaxRows = 200

func (h *UpdateHandler) renderEventBets(ctx context.Context, target replyTarget, settings chat.Settings, d eventDetail, subjectID common.UserID, subjectName string, viewer common.UserID, backData string) error {
	repo, err := h.personalBets()
	if err != nil {
		return err
	}
	bets, err := repo.UserBetsForEvent(ctx, subjectID, settings.ChatID, d.event, eventBetsMaxRows)
	if err != nil {
		return err
	}

	title := h.Texts.Get("evbets.title_mine", settings.Locale)
	if subjectID != viewer {
		title = h.Texts.Get("evbets.title_other", settings.Locale, escapeHTML(truncate(subjectName, 32)))
	}

	back := h.backButton(settings.Locale, backData)
	if len(bets) == 0 {
		kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{back}}}
		return h.respond(ctx, target, managedScreenContext(target, settings, bold(title)+"\n\n"+h.Texts.Get("evbets.empty", settings.Locale)), &kb)
	}

	var b strings.Builder
	b.WriteString(bold(title))
	const perPage = 5
	pages := (len(bets) + perPage - 1) / perPage
	page := clampPage(d.page, pages)
	start := page * perPage
	for _, bet := range bets[start:min(start+perPage, len(bets))] {
		b.WriteString("\n\n" + h.betLine(bet, settings.Locale, true, chatZone(settings)))
	}
	var rows [][]InlineButton
	if nav := paginationRow(page, pages, fmt.Sprintf("%d / %d", page+1, pages), d.route); nav != nil {
		rows = append(rows, nav)
	}
	kb := InlineKeyboard{InlineKeyboard: append(rows, []InlineButton{back})}
	return h.respond(ctx, target, managedScreenContext(target, settings, b.String()), &kb)
}

const eventParticipantPickerPageSize = 8

func (h *UpdateHandler) renderEventParticipantPicker(ctx context.Context, target replyTarget, settings chat.Settings, d eventDetail) error {
	eventID, page, backData := d.event, d.page, d.back()
	standings, err := h.Scoring.Leaderboard(ctx, settings.ChatID, scoring.ForEvent(eventID))
	if err != nil {
		return err
	}
	if len(standings) == 0 {
		kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(settings.Locale, backData)}}}
		return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("stats.empty", settings.Locale)), &kb)
	}

	maxPage := (len(standings) - 1) / eventParticipantPickerPageSize
	if page > maxPage {
		page = maxPage
	}
	if page < 0 {
		page = 0
	}
	start := page * eventParticipantPickerPageSize
	end := min(start+eventParticipantPickerPageSize, len(standings))

	var rows [][]InlineButton
	for _, s := range standings[start:end] {
		label := truncate(s.DisplayName, 28)
		detail := d
		detail.picker = false
		detail.subject = s.UserID
		rows = append(rows, []InlineButton{button(label, detail.route(0))})
	}
	totalPages := maxPage + 1
	if nav := paginationRow(page, totalPages, fmt.Sprintf("%d / %d", page+1, totalPages), func(p int) string {
		return d.route(p)
	}); nav != nil {
		rows = append(rows, nav)
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, backData)})

	text := bold(h.Texts.Get("evbets.pick_title", settings.Locale))
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}
