package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"math/bits"
	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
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

const setupAll = 1<<len(surveyOptionCounts) - 1

func (h *UpdateHandler) setupSurvey(ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	action, raw, _ := strings.Cut(strings.TrimPrefix(data, "ask:"), ":")
	value, stamp, _ := strings.Cut(raw, ":")
	mask, err := strconv.Atoi(value)
	if err != nil || mask < 0 || mask > setupAll || !s.Active {
		return true, h.expiredButton(ctx, cb.ID, s.Locale)
	}
	switch action {
	case "issues", "show", "redo":
		return h.surveyReview(ctx, cb, target, s, mask, action, stamp)
	case "history":
		return false, h.surveyHistory(ctx, cb, target, s, mask, stamp)
	}
	tab, valid := setupTab(action, stamp)
	if !valid {
		return true, h.expiredButton(ctx, cb.ID, s.Locale)
	}
	if action == "pick" {
		return false, h.pickSetup(ctx, target, s, mask, tab)
	}
	if mask == 0 {
		return false, newValidationError("empty survey selection")
	}
	questions := h.selectedQuestions(mask, s)
	signature, err := confirmationStamp(questions)
	if err != nil {
		return false, err
	}
	if action == "review" {
		return false, h.reviewSetup(ctx, target, s, questions, mask, tab, signature)
	}
	if action != "send" || signature != stamp {
		return true, h.expiredButton(ctx, cb.ID, s.Locale)
	}
	return h.queueSetup(ctx, cb, s, questions)
}

func setupTab(action, raw string) (int, bool) {
	if raw == "" || (action != "pick" && action != "review") {
		return 0, true
	}
	tab, err := strconv.Atoi(raw)
	return tab, err == nil && tab >= 0 && tab < len(surveyTabs)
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

func (h *UpdateHandler) pickSetup(ctx context.Context, target replyTarget, s chat.Settings, mask, tab int) error {
	rows := h.surveyChoices(s.Locale, tab, &mask)
	count := bits.OnesCount(uint(mask))
	var selection []InlineButton
	if mask != setupAll {
		selection = append(selection, button(h.Texts.Get("setup.all", s.Locale, len(surveyOptionCounts)), setupRoute("pick", setupAll, tab)))
	}
	if mask != 0 {
		selection = append(selection, button(h.Texts.Get("setup.clear", s.Locale), setupRoute("pick", 0, tab)))
	}
	rows = append(rows, selection)
	if mask != 0 {
		rows = append(rows, []InlineButton{button(h.Texts.Get("setup.review", s.Locale, count), setupRoute("review", mask, tab))})
	}
	if _, ok := h.Outbox.(surveyHistoryReader); ok && target.chatID.Value > 0 {
		rows = append(rows, []InlineButton{button(h.Texts.Get("setup.history", s.Locale), surveyPageData(mask, 0))})
	}
	rows = append(rows, []InlineButton{h.backButton(s.Locale, "cfg:section:surveys")})
	text := bold(h.Texts.Get("setup.title", s.Locale)) + "\n" + h.Texts.Get("setup.selected", s.Locale, count, len(surveyOptionCounts)) + "\n\n" + h.Texts.Get("setup.help", s.Locale)
	return h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) reviewSetup(ctx context.Context, target replyTarget, s chat.Settings, questions []surveyResult, mask, tab int, stamp string) error {
	topic := h.Texts.Get("setup.general", s.Locale)
	if s.DefaultTopicID != nil {
		topic = fmt.Sprintf("#%d", *s.DefaultTopicID)
	}
	lines := []string{bold(escapeHTML(s.Title)) + " · " + topic, h.Texts.Get("setup.confirm", s.Locale, len(questions))}
	for _, q := range questions {
		lines = append(lines, h.questionPreview(s.Locale, q))
	}
	rows := [][]InlineButton{{button(h.Texts.Get("setup.send", s.Locale, len(questions)), "ask:send:"+strconv.Itoa(mask)+":"+stamp)}, {h.backButton(s.Locale, setupRoute("pick", mask, tab))}}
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
	return h.surveyReceipt(ctx, cb, s, h.Texts.Get("setup.queued", s.Locale, count, len(questions)-count), "ask:pick:0")
}
