package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/platform/common"
)

// SurveyCheckPublisher verifies only the bot's own overdue polls.
type SurveyCheckPublisher struct {
	Store interface {
		BeginSurveyCheck(context.Context, string, common.ChatID, int64, *int64) (common.SurveyCheck, error)
		RecordSurveyCheckIssue(context.Context, common.SurveyCheck, common.SurveyCheckIssue) error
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
	return p.checkSettings(ctx, event.AggregateID, target)
}

func (p *SurveyCheckPublisher) checkSettings(ctx context.Context, pollID string, target surveyResult) error {
	id := common.ChatID{Value: target.ChatID}
	check, err := p.Store.BeginSurveyCheck(ctx, pollID, id, target.MessageID, target.Topic)
	if err != nil || check.CloseDate == 0 || check.Question == "" {
		return err
	}
	locale := resolveLocale(ctx, p.Chats, id)
	raw, err := p.requestSurveyCheck(ctx, target, locale)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err != nil {
		var discarded *common.DiscardedError
		if errors.As(err, &discarded) {
			return errors.Join(err, p.Store.RecordSurveyCheckIssue(saveCtx, check, common.SurveyCheckUnavailable))
		}
		return err
	}
	result, issue := target.checkedSurvey(raw, check)
	if issue != "" {
		return p.Store.RecordSurveyCheckIssue(saveCtx, check, issue)
	}
	saved, err := p.Store.CompleteSettingsSurvey(saveCtx, result)
	if err != nil || saved {
		return err
	}
	// The store verifies option labels, order and choice mode against the original.
	return p.Store.RecordSurveyCheckIssue(saveCtx, check, common.SurveyCheckMismatch)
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
		poll, issue := target.checkedPoll(raw, pollID, b.Deadline.Unix(),
			p.Texts.Get("election.question", common.LocaleRU, b.Year),
			p.Texts.Get("election.question", common.LocaleEN, b.Year))
		if issue != "" {
			return nil
		}
		var ok bool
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
	return m.inGroupTopic(s.ChatID, s.Topic)
}

func (s surveyResult) checkedPoll(raw json.RawMessage, pollID string, deadline int64, questions ...string) (ElectionPoll, common.SurveyCheckIssue) {
	var m struct {
		Message
		EditDate int64 `json:"edit_date"`
		Poll     *struct {
			ElectionPoll
			AllowsMultiple *bool `json:"allows_multiple_answers"`
		} `json:"poll"`
	}
	if json.Unmarshal(raw, &m) != nil || !s.sameSurveyTopic(m.Message) || m.MessageID != s.MessageID ||
		m.Poll == nil || m.Poll.ID != pollID || m.Poll.Anonymous == nil || !*m.Poll.Anonymous ||
		m.Poll.AllowsMultiple == nil || !slices.Contains(questions, m.Poll.Question) || m.Poll.Kind != "regular" {
		return ElectionPoll{}, common.SurveyCheckMismatch
	}
	m.Poll.Multiple = *m.Poll.AllowsMultiple
	if issue := m.Poll.recheckIssue(m.EditDate, deadline); issue != "" {
		return ElectionPoll{}, issue
	}
	return m.Poll.ElectionPoll, ""
}

func (p ElectionPoll) recheckIssue(edited, deadline int64) common.SurveyCheckIssue {
	if edited < deadline || !p.IsClosed {
		return common.SurveyCheckNotClosed
	}
	// A cached hidden tally may report zero. Only a webhook or admin can confirm it here.
	if p.TotalVoterCount == nil || *p.TotalVoterCount == 0 {
		return common.SurveyCheckNoTally
	}
	return ""
}

func (s surveyResult) checkedSurvey(raw json.RawMessage, check common.SurveyCheck) (common.SurveyClosure, common.SurveyCheckIssue) {
	poll, issue := s.checkedPoll(raw, check.PollID, check.CloseDate, check.Question)
	if issue != "" {
		return common.SurveyClosure{}, issue
	}
	result, valid := poll.surveyClosure()
	if !valid {
		return common.SurveyClosure{}, common.SurveyCheckTotals
	}
	result.ChatID = common.ChatID{Value: s.ChatID}
	result.MessageID = s.MessageID
	result.FromCheck = true
	return result, ""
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
	return editMessageButtons(ctx, client, s.ChatID, s.MessageID, buttons)
}
