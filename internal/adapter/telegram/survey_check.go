package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

// SurveyCheckPublisher only edits the bot's own overdue settings poll.
type SurveyCheckPublisher struct {
	Store interface {
		BeginSurveyCheck(context.Context, string, common.ChatID, int64, *int64) (common.SurveyReport, error)
		CompleteSettingsSurvey(context.Context, common.SurveyClosure) (bool, error)
	}
	Client *Client
	Chats  chat.Repository
	Texts  *Texts
}

func (p *SurveyCheckPublisher) Supports(kind string) bool {
	return kind == "telegram.settings-survey-check"
}

func (p *SurveyCheckPublisher) Publish(ctx context.Context, event common.OutboxMessage) error {
	var target surveyResult
	if err := json.Unmarshal([]byte(event.Payload), &target); err != nil {
		return err
	}
	if target.ChatID >= 0 || target.MessageID <= 0 || event.AggregateID == "" || (target.Topic != nil && *target.Topic <= 0) {
		return &common.DiscardedError{Reason: "invalid survey destination"}
	}
	id := common.ChatID{Value: target.ChatID}
	report, err := p.Store.BeginSurveyCheck(ctx, event.AggregateID, id, target.MessageID, target.Topic)
	if err != nil || report.CloseDate == 0 || report.Question == "" {
		return err
	}
	locale := resolveLocale(ctx, p.Chats, id)
	raw, err := p.requestSurveyCheck(ctx, target, locale)
	if err != nil {
		return err
	}
	result, ok := target.checkedSurvey(raw, event.AggregateID, report)
	if !ok {
		return nil
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, err = p.Store.CompleteSettingsSurvey(saveCtx, result)
	return err
}

func (p *SurveyCheckPublisher) requestSurveyCheck(ctx context.Context, target surveyResult, locale common.LocaleCode) (json.RawMessage, error) {
	hint := InlineButton{Text: p.Texts.Get("survey.copy_recovery", locale), CopyText: &CopyTextButton{Text: "/survey_result"}}
	raw, err := target.editSurveyButtons(ctx, p.Client, [][]InlineButton{{hint}})
	var api *APIError
	if errors.As(err, &api) && api.IsNotModified() {
		// A prior edit may have succeeded before its response was lost.
		raw, err = target.editSurveyButtons(ctx, p.Client, [][]InlineButton{})
	}
	if errors.As(err, &api) {
		if api.ErrorCode == 400 || api.ErrorCode == 403 {
			return nil, &common.DiscardedError{Reason: "unavailable"}
		}
		return nil, errors.New(common.OperationalFailure(err))
	}
	return raw, err
}

func (s surveyResult) sameSurveyTopic(m Message) bool {
	if m.Chat.ID != s.ChatID || !isGroupChat(m.Chat) {
		return false
	}
	if s.Topic == nil || m.MessageThreadID == nil {
		return s.Topic == m.MessageThreadID
	}
	return *s.Topic == *m.MessageThreadID
}

func (s surveyResult) checkedSurvey(raw json.RawMessage, pollID string, report common.SurveyReport) (common.SurveyClosure, bool) {
	var m struct {
		Message
		EditDate int64 `json:"edit_date"`
		Poll     *struct {
			ElectionPoll
			Question       string `json:"question"`
			Kind           string `json:"type"`
			AllowsMultiple *bool  `json:"allows_multiple_answers"`
		} `json:"poll"`
	}
	if json.Unmarshal(raw, &m) != nil || m.EditDate < report.CloseDate || !s.sameSurveyTopic(m.Message) || m.MessageID != s.MessageID ||
		m.Poll == nil || m.Poll.ID != pollID || m.Poll.Anonymous == nil || !*m.Poll.Anonymous || m.Poll.AllowsMultiple == nil ||
		m.Poll.Question != report.Question || m.Poll.Kind != "regular" {
		return common.SurveyClosure{}, false
	}
	// A cached hidden tally may report zero. Leave zero confirmation to the webhook or admin.
	m.Poll.Multiple = *m.Poll.AllowsMultiple
	result, valid := m.Poll.surveyClosure()
	if !valid || *result.TotalVoters == 0 {
		return common.SurveyClosure{}, false
	}
	result.ChatID = common.ChatID{Value: s.ChatID}
	result.MessageID = s.MessageID
	result.FromCheck = true
	return result, true
}

func (p *SettingsSurveyPublisher) linkSurveySummary(ctx context.Context, result surveyResult, sent Message, locale common.LocaleCode) {
	if result.MessageID <= 0 || sent.MessageID <= 0 || !result.sameSurveyTopic(sent) {
		return
	}
	buttons := [][]InlineButton{}
	if link := common.TelegramMessageURL(result.ChatID, &sent.MessageID, result.Topic); link != "" {
		buttons = append(buttons, []InlineButton{urlButton(p.Texts.Get("survey.result", locale), link)})
	}
	// A stale helper must never trigger another summary.
	_, _ = result.editSurveyButtons(ctx, p.Client, buttons)
}

func (s surveyResult) editSurveyButtons(ctx context.Context, client *Client, buttons [][]InlineButton) (json.RawMessage, error) {
	return client.Call(ctx, "editMessageReplyMarkup", map[string]any{
		"chat_id": s.ChatID, "message_id": s.MessageID, "reply_markup": InlineKeyboard{InlineKeyboard: buttons},
	})
}
