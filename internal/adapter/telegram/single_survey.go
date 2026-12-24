package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
)

func (h *UpdateHandler) surveyQuestion(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	action, raw, _ := strings.Cut(strings.TrimPrefix(data, "settings:survey:"), ":")
	index, stamp, _ := strings.Cut(raw, ":")
	n, err := strconv.Atoi(index)
	if err != nil || n < 1 || n > len(surveyOptionCounts) || !s.Active || s.ChatID.Value >= 0 || cb.From.ID <= 0 {
		return true, h.expiredButton(ctx, cb.ID, s.Locale)
	}
	if action == "list" && n < len(surveyTabs) && stamp == "" {
		return false, h.singleSurveyChoices(ctx, target, s, n)
	}
	q := queuedSetupSurvey{RequestedBy: cb.From.ID, Locale: s.Locale,
		surveyResult: h.surveyForGroup(s, n),
	}
	q.QuestionKey = strconv.Itoa(n)
	if target.chatID == s.ChatID && target.topicID != nil {
		q.Topic, q.InTopic = target.topicID, true
	}
	if action == "preview" {
		return false, h.surveyPreview(ctx, target, s, q)
	}
	if action != "send" || !q.confirmed(stamp, h.Clock.Now()) {
		return true, h.expiredButton(ctx, cb.ID, s.Locale)
	}
	return h.queueSingleSurvey(ctx, cb, s, q)
}

func (q queuedSetupSurvey) confirmation(issued string) (string, error) {
	return confirmationStamp(struct {
		Survey queuedSetupSurvey
		Issued string
	}{q, issued})
}

// Bind one confirmation to the exact preview, including its reader and destination.
func (q *queuedSetupSurvey) confirmed(stamp string, now time.Time) bool {
	issued, digest, ok := strings.Cut(stamp, ".")
	ts, err := strconv.ParseInt(issued, 36, 64)
	if !ok || err != nil || ts > now.Unix() || ts <= now.Add(-24*time.Hour).Unix() {
		return false
	}
	expected, err := q.confirmation(issued)
	if err != nil || digest != expected {
		return false
	}
	q.SetupKey = "s" + expected
	return true
}

func (h *UpdateHandler) surveyPreview(ctx context.Context, target replyTarget, s chat.Settings, q queuedSetupSurvey) error {
	issued := strconv.FormatInt(h.Clock.Now().Unix(), 36)
	stamp, err := q.confirmation(issued)
	if err != nil {
		return err
	}
	topic := h.Texts.Get("setup.general", s.Locale)
	if q.Topic != nil {
		topic = fmt.Sprintf("#%d", *q.Topic)
	}
	lines := []string{bold(escapeHTML(s.Title)) + " · " + topic, "", h.questionPreview(s.Locale, q.surveyResult), "", h.Texts.Get("survey.confirmation", s.Locale)}
	index, _ := strconv.Atoi(q.QuestionKey)
	send := "settings:survey:send:" + q.QuestionKey + ":" + issued + "." + stamp
	rows := [][]InlineButton{{button(h.Texts.Get("survey.send", s.Locale), send)}, {h.backButton(s.Locale, surveyTabRoute(questionTab(index)))}}
	return h.respond(ctx, target, strings.Join(lines, "\n"), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) queueSingleSurvey(ctx context.Context, cb *CallbackQuery, s chat.Settings, q queuedSetupSurvey) (bool, error) {
	store, ok := h.Outbox.(setupSurveyStore)
	if !ok {
		return false, fmt.Errorf("settings survey storage unavailable")
	}
	added, err := q.enqueue(ctx, store)
	if err != nil {
		return false, err
	}
	if !added {
		return h.surveyReceipt(ctx, cb, s, h.Texts.Get("survey.duplicate", s.Locale), "settings:survey")
	}
	h.logAdminAction(ctx, s.ChatID, &cb.From, "single_survey", q.QuestionKey)
	return h.surveyReceipt(ctx, cb, s, h.Texts.Get("survey.queued", s.Locale), "settings:survey")
}
