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
	TrackSettingsSurvey(context.Context, string, common.ChatID, []byte) error
	CompleteSettingsSurvey(context.Context, string, []int) error
}

type SettingsSurveyPublisher struct {
	Client *Client
	Chats  chat.Repository
	Texts  *Texts
}

type surveyResult struct {
	ChatID    int64    `json:"chatId"`
	MessageID int64    `json:"messageId,omitempty"`
	CloseDate int64    `json:"closeDate,omitempty"`
	Topic     *int64   `json:"topic"`
	Question  string   `json:"question"`
	Options   []string `json:"options"`
	Counts    []int    `json:"counts"`
}

func (p *SettingsSurveyPublisher) Supports(kind string) bool {
	return kind == "telegram.settings-survey-result"
}

func (p *SettingsSurveyPublisher) Publish(ctx context.Context, event common.OutboxMessage) error {
	var result surveyResult
	if err := json.Unmarshal([]byte(event.Payload), &result); err != nil {
		return err
	}
	if len(result.Options) != len(result.Counts) {
		return fmt.Errorf("incomplete settings survey counts")
	}
	locale := resolveLocale(ctx, p.Chats, common.ChatID{Value: result.ChatID})
	lines := []string{bold(p.Texts.Get("survey.result", locale)), escapeHTML(result.Question)}
	for i, label := range result.Options {
		lines = append(lines, fmt.Sprintf("• %s · %d", escapeHTML(label), result.Counts[i]))
	}
	lines = append(lines, p.Texts.Get("survey.apply_manually", locale))
	request := map[string]any{"chat_id": result.ChatID, "parse_mode": "HTML", "text": strings.Join(lines, "\n")}
	if result.Topic != nil {
		request["message_thread_id"] = *result.Topic
	}
	return sendToChat(ctx, p.Client, p.Chats, request)
}

const surveyQuestionPrefix = "survey.question."

var surveyOptionCounts = [...]int{3, 2, 3, 2, 4, 3, 4, 4, 3, 3, 3, 3, 4}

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
	prefix := surveyQuestionPrefix + id
	question := h.Texts.Get(prefix, settings.Locale)
	options := make([]map[string]string, 0, surveyOptionCounts[index-1])
	for i := 1; i <= surveyOptionCounts[index-1]; i++ {
		options = append(options, map[string]string{"text": h.Texts.Get(prefix+"."+strconv.Itoa(i), settings.Locale)})
	}
	switch action {
	case "preview":
		return false, h.surveyPreview(ctx, target, settings, id, question, options)
	case "send":
		return h.sendSurveyQuestion(ctx, cb, settings, target, question, options, index == 5)
	default:
		return false, fmt.Errorf("invalid survey action")
	}
}

func (h *UpdateHandler) surveyPreview(ctx context.Context, target replyTarget, settings chat.Settings, id, question string, options []map[string]string) error {
	lines := []string{bold(escapeHTML(question))}
	for _, option := range options {
		lines = append(lines, "• "+escapeHTML(option["text"]))
	}
	rows := [][]InlineButton{
		{button(h.Texts.Get("survey.send", settings.Locale), "settings:survey:send:"+id)},
		{h.backButton(settings.Locale, "settings:survey")},
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, strings.Join(lines, "\n")), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) sendSurveyQuestion(ctx context.Context, cb *CallbackQuery, settings chat.Settings, target replyTarget, question string, options []map[string]string, multiple bool) (bool, error) {
	closeDate := h.Clock.Now().Add(24 * time.Hour).Unix()
	payload := map[string]any{
		"chat_id": settings.ChatID.Value, "question": question, "options": options,
		"is_anonymous": true, "allows_multiple_answers": multiple, "hide_results_until_closes": true,
		"close_date": closeDate,
	}
	topic := settings.DefaultTopicID
	if target.chatID == settings.ChatID && target.topicID != nil {
		topic = target.topicID
	}
	if topic != nil {
		payload["message_thread_id"] = *topic
	}
	store, ok := h.Outbox.(settingsSurveyStore)
	if !ok {
		return false, fmt.Errorf("settings survey storage is unavailable")
	}
	result := surveyResult{ChatID: settings.ChatID.Value, Topic: topic, Question: question}
	for _, option := range options {
		result.Options = append(result.Options, option["text"])
	}
	raw, err := callPoll(ctx, h.Client, payload)
	if err != nil {
		return false, err
	}
	var message struct {
		MessageID int64        `json:"message_id"`
		Poll      ElectionPoll `json:"poll"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		return false, err
	}
	if message.Poll.ID == "" {
		return false, fmt.Errorf("settings survey response has no poll ID")
	}
	result.MessageID = message.MessageID
	result.CloseDate = closeDate
	encoded, err := json.Marshal(result)
	if err != nil {
		return false, err
	}
	if err := store.TrackSettingsSurvey(ctx, message.Poll.ID, settings.ChatID, encoded); err != nil {
		return false, err
	}
	return true, h.toast(ctx, cb.ID, h.Texts.Get("survey.sent", settings.Locale))
}
