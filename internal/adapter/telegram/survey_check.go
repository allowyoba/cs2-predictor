package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/platform/common"
)

// SurveyCheckPublisher verifies only the bot's own overdue polls.
type SurveyCheckPublisher struct {
	Store interface {
		BeginSurveyCheck(context.Context, string, common.ChatID, int64, *int64) (common.SurveyReport, error)
		CompleteSettingsSurvey(context.Context, common.SurveyClosure) (bool, error)
	}
	Elections interface {
		BeginElectionCheck(context.Context, string, common.ChatID, int64, *int64) (*election.Ballot, error)
		CompleteElectionCheck(context.Context, election.Ballot, []int) (bool, error)
	}
	Client *Client
	Chats  chat.Repository
	Texts  *Texts
}

func (p *SurveyCheckPublisher) Supports(kind string) bool {
	return kind == "telegram.settings-survey-check" || kind == "telegram.annual-election-check"
}

func (p *SurveyCheckPublisher) Publish(ctx context.Context, event common.OutboxMessage) error {
	var target surveyResult
	if err := json.Unmarshal([]byte(event.Payload), &target); err != nil {
		return err
	}
	if target.ChatID >= 0 || target.MessageID <= 0 || event.AggregateID == "" || (target.Topic != nil && *target.Topic <= 0) {
		return &common.DiscardedError{Reason: "invalid survey destination"}
	}
	if event.Type == "telegram.annual-election-check" {
		return p.checkElection(ctx, event.AggregateID, target)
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

func (p *SurveyCheckPublisher) checkElection(ctx context.Context, pollID string, target surveyResult) error {
	id := common.ChatID{Value: target.ChatID}
	b, err := p.Elections.BeginElectionCheck(ctx, pollID, id, target.MessageID, target.Topic)
	if err != nil || b == nil {
		return err
	}
	counts, err := stopAnnualPoll(ctx, p.Client, *b)
	edited := false
	if err != nil {
		var api *APIError
		closed := errors.As(err, &api) && api.ErrorCode == 400 && api.IsPollAlreadyClosed()
		if !closed && !errors.Is(err, errUnverifiedBallot) {
			return pollCheckError(err)
		}
		raw, err := p.requestSurveyCheck(ctx, target, resolveLocale(ctx, p.Chats, id))
		if err != nil {
			return err
		}
		// The chat language may have changed since publication.
		poll, ok := target.checkedPoll(raw, pollID, b.Deadline.Unix(),
			p.Texts.Get("election.question", common.LocaleRU, b.Year),
			p.Texts.Get("election.question", common.LocaleEN, b.Year))
		if !ok {
			return nil
		}
		if counts, ok = poll.electionCounts(*b); !ok {
			return nil
		}
		edited = true
	}

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	saved, err := p.Elections.CompleteElectionCheck(saveCtx, *b, counts)
	if saved && edited {
		_, _ = target.editSurveyButtons(ctx, p.Client, [][]InlineButton{})
	}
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
	return raw, pollCheckError(err)
}

func pollCheckError(err error) error {
	var api *APIError
	if !errors.As(err, &api) {
		return err
	}
	if api.ErrorCode == 400 || api.ErrorCode == 403 {
		return &common.DiscardedError{Reason: "unavailable"}
	}
	return errors.New(common.OperationalFailure(err))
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

func (s surveyResult) checkedPoll(raw json.RawMessage, pollID string, deadline int64, questions ...string) (ElectionPoll, bool) {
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
	if json.Unmarshal(raw, &m) != nil || m.EditDate < deadline || !s.sameSurveyTopic(m.Message) || m.MessageID != s.MessageID ||
		m.Poll == nil || m.Poll.ID != pollID || m.Poll.Anonymous == nil || !*m.Poll.Anonymous || m.Poll.AllowsMultiple == nil ||
		!slices.Contains(questions, m.Poll.Question) || m.Poll.Kind != "regular" || !m.Poll.IsClosed {
		return ElectionPoll{}, false
	}
	// A cached hidden tally may report zero. Leave zero confirmation to the webhook or admin.
	if m.Poll.TotalVoterCount == nil || *m.Poll.TotalVoterCount <= 0 {
		return ElectionPoll{}, false
	}
	m.Poll.Multiple = *m.Poll.AllowsMultiple
	return m.Poll.ElectionPoll, true
}

func (s surveyResult) checkedSurvey(raw json.RawMessage, pollID string, report common.SurveyReport) (common.SurveyClosure, bool) {
	poll, ok := s.checkedPoll(raw, pollID, report.CloseDate, report.Question)
	if !ok {
		return common.SurveyClosure{}, false
	}
	result, valid := poll.surveyClosure()
	if !valid {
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
