package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type surveyHistoryReader interface {
	SurveyReports(context.Context, common.ChatID, int, int) ([]common.SurveyReport, error)
}

const surveysPerPage = 3

func surveyPageData(mask, page int) string {
	return fmt.Sprintf("ask:history:%d:%d", mask, page)
}

func (h *UpdateHandler) surveyHistory(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, mask int, raw string) error {
	if target.chatID.Value <= 0 || target.chatID.Value != cb.From.ID || s.ChatID.Value >= 0 {
		return chat.ErrAccessDenied
	}
	reader, ok := h.Outbox.(surveyHistoryReader)
	index, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || !ok {
		return newValidationError("invalid survey history page")
	}
	page := int(index)
	list, err := reader.SurveyReports(ctx, s.ChatID, surveysPerPage+1, page*surveysPerPage)
	if err != nil {
		return err
	}
	lines := []string{bold(h.Texts.Get("setup.history", s.Locale))}
	var rows [][]InlineButton
	if review, ok := h.Outbox.(surveyReviewStore); ok {
		issues, err := review.SurveyDeliveries(ctx, s.ChatID, "", 1, 0)
		if err != nil {
			return err
		}
		if len(issues) > 0 {
			rows = append(rows, []InlineButton{button(h.Texts.Get("setup.issues", s.Locale), surveyIssuePageData(mask, 0))})
		}
	}
	if len(list) == 0 && len(rows) == 0 {
		lines = append(lines, h.Texts.Get("setup.no_history", s.Locale))
	}
	for i, item := range list[:min(len(list), surveysPerPage)] {
		no := i + 1 + page*surveysPerPage
		lines = append(lines, h.surveyReport(item, s, no))
		links := h.surveyLinks(item, s, no)
		if len(links) > 0 {
			rows = append(rows, links)
		}
	}
	nav := h.surveyNavigation(s.Locale, mask, page, len(list), surveyPageData)
	rows = append(rows, nav, []InlineButton{h.backButton(s.Locale, "ask:pick:"+strconv.Itoa(mask))})
	return h.respond(ctx, target, managedScreenContext(target, s, strings.Join(lines, "\n\n")), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) surveyReport(item common.SurveyReport, s chat.Settings, no int) string {
	title := bold(fmt.Sprintf("%d. %s", no, escapeHTML(truncate(item.Question, 300))))
	if !item.Completed {
		return title + "\n" + h.pendingSurveyStatus(item, s)
	}
	key := "setup.unconfirmed"
	switch {
	case item.Delivered:
		key = "setup.delivered"
	case item.Archived:
		key = "setup.archive"
	}
	lines := []string{title, h.Texts.Get(key, s.Locale)}
	if len(item.Options) == 0 || len(item.Counts) != len(item.Options) {
		return strings.Join(append(lines, h.Texts.Get("setup.incomplete", s.Locale)), "\n")
	}
	if item.TotalVoters != nil {
		lines = append(lines, h.Texts.Get("survey.voters", s.Locale, *item.TotalVoters))
	}
	for i, label := range item.Options {
		lines = append(lines, fmt.Sprintf("• %s · %d", escapeHTML(truncate(label, 100)), item.Counts[i]))
	}
	return strings.Join(lines, "\n")
}

func (h *UpdateHandler) pendingSurveyStatus(item common.SurveyReport, s chat.Settings) string {
	switch item.ClosureIssue {
	case "mode":
		return h.Texts.Get("setup.reject_mode", s.Locale)
	case "options":
		return h.Texts.Get("setup.reject_options", s.Locale)
	case "totals":
		return h.Texts.Get("setup.reject_totals", s.Locale)
	}
	if item.CloseDate <= 0 {
		return h.Texts.Get("setup.unknown", s.Locale)
	}
	deadline := time.Unix(item.CloseDate, 0).In(chat.ZoneOrDefault(s.Timezone))
	switch now := h.Clock.Now(); {
	case now.Before(deadline):
		return h.Texts.Get("setup.open_until", s.Locale, nativeTime(deadline, deadline.Format("02.01 15:04 MST")))
	case now.Before(deadline.Add(5 * time.Minute)):
		return h.Texts.Get("setup.waiting", s.Locale)
	case item.RecheckIssue.Valid():
		key := "setup.recheck_" + string(item.RecheckIssue)
		return h.Texts.Get(key, s.Locale)
	case item.OpenUpdateSeen:
		return h.Texts.Get("setup.open_only", s.Locale)
	default:
		return h.Texts.Get("survey.reply_required", s.Locale)
	}
}

func (h *UpdateHandler) surveyLinks(item common.SurveyReport, s chat.Settings, no int) []InlineButton {
	var links []InlineButton
	if link := common.TelegramMessageURL(s.ChatID.Value, &item.MessageID, item.Topic); link != "" {
		links = append(links, urlButton(h.Texts.Get("setup.open_poll", s.Locale, no), link))
	}
	if link := common.TelegramMessageURL(s.ChatID.Value, &item.ResultMessageID, item.Topic); item.Delivered && item.Completed && link != "" {
		links = append(links, urlButton(h.Texts.Get("setup.open_summary", s.Locale, no), link))
	}
	return links
}

func (h *UpdateHandler) surveyNavigation(locale common.LocaleCode, mask, page, count int, data func(int, int) string) []InlineButton {
	var nav []InlineButton
	if page > 0 {
		nav = append(nav, button("‹ "+strconv.Itoa(page), data(mask, page-1)))
	}
	nav = append(nav, button(h.Texts.Get("host.refresh", locale), data(mask, page)))
	if count > surveysPerPage {
		nav = append(nav, button(strconv.Itoa(page+2)+" ›", data(mask, page+1)))
	}
	return nav
}
