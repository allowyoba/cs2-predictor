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
)

type settingsSurveyStore interface {
	RecordOpenSurvey(context.Context, string) error
	RecordIncompleteSurvey(context.Context, string) error
	TrackSettingsSurvey(context.Context, string, common.ChatID, []byte) error
	CompleteSettingsSurvey(context.Context, common.SurveyClosure) (bool, error)
}

func (h *UpdateHandler) observeAnonymousPoll(ctx context.Context, p ElectionPoll) error {
	survey, ok := h.Outbox.(settingsSurveyStore)
	if !p.IsClosed {
		if ok {
			return survey.RecordOpenSurvey(ctx, p.ID)
		}
		return nil
	}
	if ok {
		if result, valid := p.surveyClosure(); valid {
			applied, err := survey.CompleteSettingsSurvey(ctx, result)
			if err != nil {
				return err
			}
			if applied {
				loggerFrom(ctx, h.Log).Info("settings survey result queued")
				return nil
			}
		} else if err := survey.RecordIncompleteSurvey(ctx, p.ID); err != nil {
			return err
		}
	}
	_, err := h.closeAnnualPoll(ctx, p, nil)
	return err
}

type SettingsSurveyPublisher struct {
	Store interface {
		surveyDeliveryStore
		SurveyResultSent(context.Context, string) (bool, error)
		MarkSurveyResultSent(context.Context, string, int64) error
	}
	Client *Client
	Chats  chat.Repository
	Texts  *Texts
}

type surveyResult struct {
	Attempt     string     `json:"surveyAttempt,omitempty"`
	AttemptAt   time.Time  `json:"surveyAttemptAt,omitzero"`
	RecheckAt   *time.Time `json:"recheckAt,omitempty"`
	SetupKey    string     `json:"setupKey,omitempty"`
	Multiple    bool       `json:"multiple"`
	ChatID      int64      `json:"chatId"`
	MessageID   int64      `json:"messageId,omitempty"`
	CloseDate   int64      `json:"closeDate,omitempty"`
	Topic       *int64     `json:"topic"`
	Question    string     `json:"question"`
	Options     []string   `json:"options"`
	Counts      []int      `json:"counts,omitempty"`
	TotalVoters *int       `json:"totalVoters,omitempty"`
}

func (p *SettingsSurveyPublisher) Supports(kind string) bool {
	return kind == "telegram.settings-survey-result"
}

func (p *SettingsSurveyPublisher) Publish(ctx context.Context, event common.OutboxMessage) error {
	if p.Store == nil {
		return fmt.Errorf("settings survey storage unavailable")
	}
	sent, err := p.Store.SurveyResultSent(ctx, event.AggregateID)
	if err != nil || sent {
		return err
	}
	var result surveyResult
	if err := json.Unmarshal([]byte(event.Payload), &result); err != nil {
		return err
	}
	if result.Attempt != "" {
		return errSurveyUnconfirmed
	}
	if len(result.Options) < 2 || len(result.Options) != len(result.Counts) {
		return fmt.Errorf("incomplete settings survey counts")
	}
	// A failed destination lookup is safe to retry before claiming the send.
	settings, err := p.Chats.Find(ctx, common.ChatID{Value: result.ChatID})
	if err != nil {
		return err
	}
	if result.ChatID >= 0 || settings == nil || !settings.Active || settings.ChatID.Value != result.ChatID {
		return &common.DiscardedError{Reason: "destination chat is inactive"}
	}
	return sendSurveyOnce(ctx, p.Store, event, func() error {
		return p.publishSummary(ctx, event.AggregateID, result, settings.Locale)
	})
}

func (p *SettingsSurveyPublisher) publishSummary(ctx context.Context, pollID string, result surveyResult, locale common.LocaleCode) error {
	request := map[string]any{"chat_id": result.ChatID, "parse_mode": "HTML", "text": result.summaryText(p.Texts, locale)}
	if result.Topic != nil {
		request["message_thread_id"] = *result.Topic
	}
	raw, err := p.sendSummary(ctx, request, result.Topic)
	if err != nil {
		return err
	}
	receiptCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var sent Message
	if json.Unmarshal(raw, &sent) != nil || sent.MessageID <= 0 {
		return errSurveyUnconfirmed
	}
	if err := p.Store.MarkSurveyResultSent(receiptCtx, pollID, sent.MessageID); err != nil {
		return err
	}
	if result.RecheckAt != nil && chatIDFromPayload(request) == result.ChatID {
		p.linkSurveySummary(receiptCtx, result, sent, locale)
	}
	return nil
}

func (result surveyResult) summaryText(texts *Texts, locale common.LocaleCode) string {
	lines := []string{bold(texts.Get("survey.result", locale)), escapeHTML(result.Question)}
	if result.TotalVoters != nil {
		lines = append(lines, texts.Get("survey.voters", locale, *result.TotalVoters))
	}
	for i, label := range result.Options {
		lines = append(lines, fmt.Sprintf("• %s · %d", escapeHTML(label), result.Counts[i]))
	}
	lines = append(lines, texts.Get("survey.apply_manually", locale))
	return strings.Join(lines, "\n")
}

func (p *SettingsSurveyPublisher) sendSummary(ctx context.Context, request map[string]any, topic *int64) (json.RawMessage, error) {
	if topic == nil {
		return sendCheckedChatMessage(ctx, p.Client, p.Chats, request)
	}
	// A missing survey topic must not redirect the results to the whole group.
	return p.Client.Call(ctx, "sendMessage", request)
}

const surveyQuestionPrefix = "survey.question."

var surveyOptionCounts = [...]int{4, 2, 3, 2, 4, 3, 4, 4, 3, 3, 3, 3, 4}

func (h *UpdateHandler) surveyMenu(ctx context.Context, target replyTarget, settings chat.Settings) error {
	rows := make([][]InlineButton, 0, len(surveyOptionCounts)+1)
	for i := range surveyOptionCounts {
		id := strconv.Itoa(i + 1)
		rows = append(rows, []InlineButton{button(h.Texts.Get(surveyQuestionPrefix+id, settings.Locale), "settings:survey:preview:"+id)})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "settings:section:messages")})
	text := bold(h.Texts.Get("survey.title", settings.Locale)) + "\n\n" + h.Texts.Get("survey.description", settings.Locale)
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) surveyQuestion(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	action, raw, _ := strings.Cut(strings.TrimPrefix(data, "settings:survey:"), ":")
	index, err := strconv.Atoi(raw)
	if err != nil || index < 1 || index > len(surveyOptionCounts) {
		return false, fmt.Errorf("invalid survey question")
	}
	id := strconv.Itoa(index)
	question, options := h.surveyOptions(settings.Locale, index)
	switch action {
	case "preview":
		return false, h.surveyPreview(ctx, target, settings, id, question, options)
	case "send":
		return h.sendSurveyQuestion(ctx, cb, settings, target, question, options, index == 5)
	default:
		return false, fmt.Errorf("invalid survey action")
	}
}

func (h *UpdateHandler) surveyPreview(ctx context.Context, target replyTarget, settings chat.Settings, id, question string, options []string) error {
	lines := []string{bold(escapeHTML(question))}
	for _, option := range options {
		lines = append(lines, "• "+escapeHTML(option))
	}
	rows := [][]InlineButton{
		{button(h.Texts.Get("survey.send", settings.Locale), "settings:survey:send:"+id)},
		{h.backButton(settings.Locale, "settings:survey")},
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, strings.Join(lines, "\n")), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) sendSurveyQuestion(ctx context.Context, cb *CallbackQuery, settings chat.Settings, target replyTarget, question string, options []string, multiple bool) (bool, error) {
	topic := settings.DefaultTopicID
	if target.chatID == settings.ChatID && target.topicID != nil {
		topic = target.topicID
	}
	store, ok := h.Outbox.(settingsSurveyStore)
	if !ok {
		return false, fmt.Errorf("settings survey storage is unavailable")
	}
	result := surveyResult{ChatID: settings.ChatID.Value, Topic: topic, Question: question, Options: options, Multiple: multiple}
	if err := publishSurvey(ctx, h.Client, store, h.Clock, result); err != nil {
		return false, err
	}
	return true, h.toast(ctx, cb.ID, h.Texts.Get("survey.sent", settings.Locale))
}

func publishSurvey(ctx context.Context, client *Client, store settingsSurveyStore, clock common.Clock, result surveyResult) error {
	options := make([]map[string]string, len(result.Options))
	for i, label := range result.Options {
		options[i] = map[string]string{"text": label}
	}
	question, multiple, topic := result.Question, result.Multiple, result.Topic
	closeDate := clock.Now().Add(24 * time.Hour).Unix()
	payload := map[string]any{
		"chat_id": result.ChatID, "question": question, "options": options,
		"is_anonymous": true, "allows_revoting": true, "allows_multiple_answers": multiple, "hide_results_until_closes": true,
		"close_date": closeDate,
	}
	if topic != nil {
		payload["message_thread_id"] = *topic
	}
	raw, err := callPoll(ctx, client, payload)
	if err != nil {
		return err
	}
	var message struct {
		MessageID int64        `json:"message_id"`
		Poll      ElectionPoll `json:"poll"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		return err
	}
	if message.Poll.ID == "" || message.MessageID <= 0 {
		return fmt.Errorf("settings survey response lacks message or poll ID")
	}
	result.MessageID = message.MessageID
	result.CloseDate = closeDate
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	receiptCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return store.TrackSettingsSurvey(receiptCtx, message.Poll.ID, common.ChatID{Value: result.ChatID}, encoded)
}
func (h *UpdateHandler) surveyOptions(locale common.LocaleCode, index int) (string, []string) {
	prefix := surveyQuestionPrefix + strconv.Itoa(index)
	labels := make([]string, surveyOptionCounts[index-1])
	for i := range labels {
		labels[i] = h.Texts.Get(prefix+"."+strconv.Itoa(i+1), locale)
	}
	return h.Texts.Get(prefix, locale), labels
}
