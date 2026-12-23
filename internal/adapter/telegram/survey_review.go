package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
)

type surveyReviewStore interface {
	SurveyDeliveries(context.Context, common.ChatID, string, int, int) ([]common.OutboxMessage, error)
	RetrySurveyDelivery(context.Context, common.ChatID, string) (bool, error)
	ConfirmSurveyDelivery(context.Context, common.ChatID, string, int64, string, int64) (bool, error)
}

type surveyIssue struct {
	surveyResult
	summary bool
}

func readSurveyIssues(ctx context.Context, store surveyReviewStore, id common.ChatID, token string, limit, offset int) ([]surveyIssue, error) {
	events, err := store.SurveyDeliveries(ctx, id, token, limit, offset)
	if err != nil {
		return nil, err
	}
	issues := make([]surveyIssue, 0, len(events))
	for _, event := range events {
		item := surveyIssue{summary: event.Type == "telegram.settings-survey-result"}
		if err := json.Unmarshal([]byte(event.Payload), &item.surveyResult); err != nil {
			return nil, err
		}
		if _, err := uuid.Parse(item.Attempt); err != nil || item.AttemptAt.IsZero() || item.ChatID != id.Value || item.Question == "" || len(item.Options) < 2 ||
			(item.summary && len(item.Options) != len(item.Counts)) || (!item.summary && event.Type != "telegram.setup-survey") {
			return nil, newValidationError("invalid survey attempt")
		}
		issues = append(issues, item)
	}
	return issues, nil
}

func (item surveyIssue) label(texts *Texts, s chat.Settings) string {
	topic := texts.Get("setup.general", s.Locale)
	if item.Topic != nil {
		topic = fmt.Sprintf("#%d", *item.Topic)
	}
	kind := "setup.review_poll"
	if item.summary {
		kind = "setup.review_summary"
	}
	when := item.AttemptAt.In(chat.ZoneOrDefault(s.Timezone)).Format("02.01 15:04 MST")
	return bold(escapeHTML(item.Question)) + "\n" + texts.Get(kind, s.Locale) + " · " + topic + " · " + escapeHTML(when)
}

func (h *UpdateHandler) surveyReview(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, mask int, action, stamp string) (bool, error) {
	if target.chatID.Value <= 0 || target.chatID.Value != cb.From.ID || s.ChatID.Value >= 0 {
		return false, chat.ErrAccessDenied
	}
	store, ok := h.Outbox.(surveyReviewStore)
	if !ok {
		return false, newValidationError("survey review unavailable")
	}
	if action == "issues" {
		page, err := strconv.ParseUint(stamp, 10, 16)
		if err != nil {
			return false, newValidationError("invalid survey review page")
		}
		return false, h.surveyIssuePage(ctx, target, store, s, mask, int(page))
	}
	token, err := uuid.Parse(stamp)
	if err != nil {
		return false, newValidationError("invalid survey attempt")
	}
	issues, err := readSurveyIssues(ctx, store, s.ChatID, token.String(), 2, 0)
	if err != nil {
		return false, err
	}
	if len(issues) != 1 {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("callback.expired", s.Locale))
	}
	item := issues[0]
	if action == "show" {
		return false, h.reviewSurveyIssue(ctx, target, s, mask, item)
	}
	if action != "redo" || h.Clock.Now().Before(item.AttemptAt.Add(5*time.Minute)) {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("callback.expired", s.Locale))
	}
	return h.retrySurveyIssue(ctx, cb, target, store, s, mask, item)
}

func (h *UpdateHandler) retrySurveyIssue(ctx context.Context, cb *CallbackQuery, target replyTarget, store surveyReviewStore, s chat.Settings, mask int, item surveyIssue) (bool, error) {
	changed, err := store.RetrySurveyDelivery(ctx, s.ChatID, item.Attempt)
	if err != nil {
		return false, err
	}
	if !changed {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("callback.expired", s.Locale))
	}
	h.logAdminAction(ctx, s.ChatID, &cb.From, "survey_retry", "")
	if err := h.toast(ctx, cb.ID, h.Texts.Get("setup.requeued", s.Locale)); err != nil {
		return true, err
	}
	return true, h.surveyIssuePage(ctx, target, store, s, mask, 0)
}

func surveyIssuePageData(mask, page int) string {
	return fmt.Sprintf("setup:issues:%d:%d", mask, page)
}

func (h *UpdateHandler) surveyIssuePage(ctx context.Context, target replyTarget, store surveyReviewStore, s chat.Settings, mask, page int) error {
	issues, err := readSurveyIssues(ctx, store, s.ChatID, "", surveysPerPage+1, page*surveysPerPage)
	if err != nil {
		return err
	}
	text := bold(h.Texts.Get("setup.issues", s.Locale))
	var rows [][]InlineButton
	if len(issues) == 0 {
		text += "\n\n" + h.Texts.Get("setup.no_issues", s.Locale)
	}
	for i, item := range issues[:min(len(issues), surveysPerPage)] {
		text += fmt.Sprintf("\n\n%d. %s", i+1, item.label(h.Texts, s))
		token, _ := uuid.Parse(item.Attempt)
		rows = append(rows, []InlineButton{button(h.Texts.Get("setup.review_issue", s.Locale, i+1), fmt.Sprintf("setup:show:%d:%s", mask, compactUUID(token)))})
	}
	nav := h.surveyNavigation(s.Locale, mask, page, len(issues), surveyIssuePageData)
	rows = append(rows, nav, []InlineButton{h.backButton(s.Locale, surveyPageData(mask, 0))})
	return h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) reviewSurveyIssue(ctx context.Context, target replyTarget, s chat.Settings, mask int, item surveyIssue) error {
	details := make([]string, len(item.Options))
	for i, option := range item.Options {
		details[i] = "• " + escapeHTML(option)
		if item.summary {
			details[i] += fmt.Sprintf(" · %d", item.Counts[i])
		}
	}
	text := item.label(h.Texts, s) + "\n" + strings.Join(details, "\n") + "\n\n" + h.Texts.Get("setup.check_original", s.Locale)
	var rows [][]InlineButton
	if item.summary {
		if link := common.TelegramMessageURL(s.ChatID.Value, &item.MessageID, item.Topic); link != "" {
			rows = append(rows, []InlineButton{urlButton(h.Texts.Get("setup.original", s.Locale), link)})
		}
	}
	if h.Clock.Now().Before(item.AttemptAt.Add(5 * time.Minute)) {
		text += "\n\n" + h.Texts.Get("setup.retry_wait", s.Locale)
	} else {
		token, _ := uuid.Parse(item.Attempt)
		retry := button(h.Texts.Get("setup.retry_absent", s.Locale), fmt.Sprintf("setup:redo:%d:%s", mask, compactUUID(token)))
		retry.Style = "danger"
		rows = append(rows, []InlineButton{retry})
	}
	rows = append(rows, []InlineButton{h.backButton(s.Locale, surveyIssuePageData(mask, 0))})
	return h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}
