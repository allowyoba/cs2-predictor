package telegram

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

type setupSurveyStore interface {
	settingsSurveyStore
	surveyDeliveryStore
	QueueSetupSurvey(context.Context, common.ChatID, string, string) (bool, error)
	SetupSurveySent(context.Context, common.ChatID, string) (bool, error)
}

type SetupSurveyPublisher struct {
	Client        *Client
	Store         setupSurveyStore
	Clock         common.Clock
	Chats         chat.Repository
	Authorization *chat.AuthorizationService
}

// Keep the requester in the queue only, outside the poll history.
type queuedSetupSurvey struct {
	surveyResult
	InTopic     bool              `json:"inTopic,omitempty"`
	RequestedBy int64             `json:"requestedBy"`
	Locale      common.LocaleCode `json:"locale"`
}

func (p *SetupSurveyPublisher) Supports(kind string) bool { return kind == "telegram.setup-survey" }
func (p *SetupSurveyPublisher) Publish(ctx context.Context, event common.OutboxMessage) error {
	var q queuedSetupSurvey
	if err := json.Unmarshal([]byte(event.Payload), &q); err != nil {
		return err
	}
	id := common.ChatID{Value: q.ChatID}
	sent, err := p.Store.SetupSurveySent(ctx, id, q.SetupKey)
	if err != nil || sent {
		return err
	}
	if q.Attempt != "" {
		return errSurveyUnconfirmed
	}
	if q.RequestedBy <= 0 {
		return &common.DiscardedError{Reason: "setup confirmation expired"}
	}
	allowed, err := q.allowed(ctx, p.Authorization)
	if err != nil {
		return err
	}
	if !allowed {
		return &common.DiscardedError{Reason: "setup permission revoked"}
	}
	settings, err := p.Chats.Find(ctx, id)
	if err != nil {
		return err
	}
	if !q.matchesDestination(settings) {
		return &common.DiscardedError{Reason: "setup destination changed"}
	}
	return sendSurveyOnce(ctx, p.Store, event, func() error { return publishSurvey(ctx, p.Client, p.Store, p.Clock, q.surveyResult) })
}

func (q queuedSetupSurvey) allowed(ctx context.Context, auth *chat.AuthorizationService) (bool, error) {
	id, user := common.ChatID{Value: q.ChatID}, common.UserID{Value: q.RequestedBy}
	if q.QuestionKey != "" && strings.HasPrefix(q.SetupKey, "s") {
		return auth.HasPermission(ctx, id, user, chat.PermissionManageGroupSettings)
	}
	return auth.IsTelegramAdmin(ctx, id, user)
}

func (q queuedSetupSurvey) matchesDestination(s *chat.Settings) bool {
	if s == nil || s.ChatID.Value != q.ChatID || !s.Active || s.Locale != q.Locale {
		return false
	}
	if q.InTopic {
		return q.QuestionKey != "" && q.Topic != nil && *q.Topic > 0
	}
	if s.DefaultTopicID == nil || q.Topic == nil {
		return s.DefaultTopicID == q.Topic
	}
	return *s.DefaultTopicID == *q.Topic
}

func (q queuedSetupSurvey) enqueue(ctx context.Context, store setupSurveyStore) (bool, error) {
	data, err := json.Marshal(q)
	if err != nil {
		return false, err
	}
	return store.QueueSetupSurvey(ctx, common.ChatID{Value: q.ChatID}, q.SetupKey, string(data))
}

func surveyStamp(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded))[:12], nil
}

const setupAll = 1<<len(surveyOptionCounts) - 1

func (h *UpdateHandler) setupSurvey(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	action, raw, _ := strings.Cut(strings.TrimPrefix(data, "setup:"), ":")
	value, stamp, _ := strings.Cut(raw, ":")
	mask, err := strconv.Atoi(value)
	if err != nil || mask < 0 || mask > setupAll || !s.Active {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("callback.expired", s.Locale))
	}
	switch action {
	case "issues", "show", "redo":
		return h.surveyReview(ctx, cb, target, s, mask, action, stamp)
	case "history":
		return false, h.surveyHistory(ctx, cb, target, s, mask, stamp)
	case "pick":
		return false, h.pickSetup(ctx, target, s, mask)
	}
	if mask == 0 {
		return false, newValidationError("empty survey selection")
	}
	questions := h.selectedQuestions(mask, s)
	signature, err := surveyStamp(questions)
	if err != nil {
		return false, err
	}
	if action == "review" {
		return false, h.reviewSetup(ctx, target, s, questions, value, signature)
	}
	if action != "send" || signature != stamp {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("callback.expired", s.Locale))
	}
	return h.queueSetup(ctx, cb, s, questions)
}

func (h *UpdateHandler) selectedQuestions(mask int, s chat.Settings) []surveyResult {
	var questions []surveyResult
	for i := range surveyOptionCounts {
		if mask&(1<<i) == 0 {
			continue
		}
		q := h.surveyForGroup(s, i+1)
		q.SetupKey = strconv.Itoa(i + 1)
		questions = append(questions, q)
	}
	return questions
}

func (h *UpdateHandler) pickSetup(ctx context.Context, target replyTarget, s chat.Settings, mask int) error {
	var rows [][]InlineButton
	if _, ok := h.Outbox.(surveyHistoryReader); ok && target.chatID.Value > 0 {
		rows = append(rows, []InlineButton{button(h.Texts.Get("setup.history", s.Locale), surveyPageData(mask, 0))})
	}
	for i := range surveyOptionCounts {
		q, _ := h.surveyOptions(s.Locale, i+1)
		bit := 1 << i
		rows = append(rows, []InlineButton{button(statsFilterLabel(mask&bit != 0, q), "setup:pick:"+strconv.Itoa(mask^bit))})
	}
	rows = append(rows, []InlineButton{button(h.Texts.Get("setup.all", s.Locale), "setup:pick:"+strconv.Itoa(setupAll)), button(h.Texts.Get("setup.clear", s.Locale), "setup:pick:0")})
	if mask != 0 {
		rows = append(rows, []InlineButton{button(h.Texts.Get("setup.review", s.Locale), "setup:review:"+strconv.Itoa(mask))})
	}
	rows = append(rows, []InlineButton{h.backButton(s.Locale, "settings:root")})
	text := bold(h.Texts.Get("setup.title", s.Locale)) + "\n\n" + h.Texts.Get("setup.help", s.Locale)
	return h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) reviewSetup(ctx context.Context, target replyTarget, s chat.Settings, questions []surveyResult, value, stamp string) error {
	topic := h.Texts.Get("setup.general", s.Locale)
	if s.DefaultTopicID != nil {
		topic = fmt.Sprintf("#%d", *s.DefaultTopicID)
	}
	lines := []string{bold(escapeHTML(s.Title)) + " · " + topic, h.Texts.Get("setup.help", s.Locale)}
	for _, q := range questions {
		lines = append(lines, bold(escapeHTML(q.Question))+"\n"+escapeHTML(strings.Join(q.Options, " · ")))
	}
	rows := [][]InlineButton{{button(h.Texts.Get("setup.send", s.Locale, len(questions)), "setup:send:"+value+":"+stamp)}, {h.backButton(s.Locale, "setup:pick:"+value)}}
	return h.respond(ctx, target, strings.Join(lines, "\n\n"), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) queueSetup(ctx context.Context, cb *CallbackQuery, s chat.Settings, questions []surveyResult) (bool, error) {
	store, ok := h.Outbox.(setupSurveyStore)
	if !ok || h.RunTx == nil {
		return false, fmt.Errorf("setup survey storage unavailable")
	}
	count := 0
	err := h.RunTx(ctx, func(tx context.Context) error {
		for _, q := range questions {
			job := queuedSetupSurvey{surveyResult: q, RequestedBy: cb.From.ID, Locale: s.Locale}
			added, err := job.enqueue(tx, store)
			if err != nil {
				return err
			}
			if added {
				count++
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if count > 0 {
		h.logAdminAction(ctx, s.ChatID, &cb.From, "setup_survey", strconv.Itoa(count))
	}
	return true, h.toast(ctx, cb.ID, h.Texts.Get("setup.queued", s.Locale, count, len(questions)-count))
}
