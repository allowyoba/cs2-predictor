package telegram

import (
	"context"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func (h *UpdateHandler) recordsScreen(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, group *chat.Settings, args []string) error {
	reader, ok := h.Scoring.(scoring.PlayerProgressReader)
	share := args[1] == "share"
	if !ok || (len(args) == 5 && args[3] != "0") || (share && len(args) != 5) {
		return h.refuse(ctx, target, locale, "d:home")
	}
	report, err := reader.PlayerProgress(ctx, &group.ChatID, user, "", h.Clock.Now())
	if err != nil {
		return err
	}
	title := bold(h.Texts.Get("records.title", locale)) + " · " + escapeHTML(truncate(group.Title, 36))
	back := []InlineButton{h.backButton(locale, playerParent(seasonOrigin(args), group.ChatID))}
	if report.Records.Predictions == 0 {
		return h.respond(ctx, target, title+"\n\n"+h.Texts.Get("records.no_data", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}
	caption, scene := h.recordCard(locale, report.Records)
	ctx = withCard(ctx, h.Cards, group.ChatID, scene)
	if share {
		// A separate, keyboard-free message in the requester's DM. Forwarding is their choice.
		return h.send(ctx, common.ChatID(user), caption, nil, nil)
	}
	rows := [][]InlineButton{}
	text := title + "\n" + escapeHTML(report.Timezone) + "\n\n" + caption
	if s := surfaceFrom(ctx); s == nil || s.menu == nil {
		rows = append(rows, []InlineButton{button(h.Texts.Get("records.share", locale), seasonRoute(seasonOrigin(args), "share", group.ChatID, 0))})
		text += "\n\n" + h.Texts.Get("records.note", locale)
	}
	rows = append(rows, back)
	return h.respond(richContext(ctx, []any{richParagraph(text)}), target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) recordCard(locale common.LocaleCode, r scoring.PlayerRecords) (string, matchcard.Scene) {
	date := r.BestDay
	if day, err := time.Parse(time.DateOnly, date); err == nil && locale.Language() == "ru" {
		date = day.Format("02.01.2006")
	}
	best := h.Texts.Get("records.best", locale, r.BestPoints, escapeHTML(date))
	run := h.Texts.Get("records.run", locale, r.LongestRun)
	exact := h.Texts.Get("records.exact", locale, r.ExactRun)
	stats := h.Texts.Get("records.stats", locale, r.Predictions, r.ActiveDays)
	scene := matchcard.Scene{Kind: "record", Header: h.Texts.Get("records.badge", locale), English: locale.Language() == "en", Score: strconv.Itoa(r.BestPoints), Footer: h.Texts.Get("records.points", locale), First: run + " · " + exact}
	if r.BestPoints <= 0 {
		scene.Score = strconv.Itoa(r.ActiveDays)
		scene.Footer = h.Texts.Get("records.active", locale)
	}
	return strings.Join([]string{bold(best), run, exact, stats}, "\n"), scene
}
