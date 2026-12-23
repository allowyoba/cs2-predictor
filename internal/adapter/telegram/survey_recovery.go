package telegram

import (
	"context"
	"slices"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

func (p ElectionPoll) surveyClosure() (common.SurveyClosure, bool) {
	if (p.Anonymous != nil && !*p.Anonymous) || !p.IsClosed || p.ID == "" || len(p.Options) == 0 || p.TotalVoterCount == nil || *p.TotalVoterCount < 0 {
		return common.SurveyClosure{}, false
	}
	result := common.SurveyClosure{PollID: p.ID, TotalVoters: p.TotalVoterCount, Multiple: p.Multiple}
	sum := 0
	for _, opt := range p.Options {
		if opt.Text == "" || opt.VoterCount == nil || *opt.VoterCount < 0 || *opt.VoterCount > *p.TotalVoterCount {
			return common.SurveyClosure{}, false
		}
		result.Options = append(result.Options, opt.Text)
		result.Counts = append(result.Counts, *opt.VoterCount)
		sum += *opt.VoterCount
	}
	return result, sum >= *p.TotalVoterCount && (p.Multiple || sum == *p.TotalVoterCount)
}

func (h *UpdateHandler) surveyRecoveryCommand(text string) bool {
	name, bot, explicit := strings.Cut(text, "@")
	return name == "/survey_result" && (!explicit || bot != "" && strings.EqualFold(bot, h.BotUsername))
}

func (h *UpdateHandler) recoverSurvey(ctx context.Context, msg *Message, s chat.Settings) error {
	if msg.From == nil || !isGroupChat(msg.Chat) || !s.Active {
		return chat.ErrAccessDenied
	}
	user := common.UserID{Value: msg.From.ID}
	if err := h.requireTelegramAdmin(ctx, s.ChatID, user); err != nil {
		return err
	}
	reply := msg.ReplyToMessage
	if reply == nil || reply.Chat.ID != s.ChatID.Value || reply.MessageID <= 0 {
		return h.sendText(ctx, s.ChatID, h.Texts.Get("survey.reply_required", s.Locale), msg.MessageThreadID)
	}
	if recovered, err := h.recoverSurveyDelivery(ctx, reply, s); err != nil {
		return err
	} else if recovered {
		h.logAdminAction(ctx, s.ChatID, msg.From, "survey_delivery", "")
		if reply.Poll == nil || !reply.Poll.IsClosed {
			return nil
		}
	}
	if reply.Poll == nil {
		return h.sendText(ctx, s.ChatID, h.Texts.Get("survey.reply_required", s.Locale), msg.MessageThreadID)
	}
	return h.recoverClosedPoll(ctx, msg, s)
}

func (h *UpdateHandler) recoverClosedPoll(ctx context.Context, msg *Message, s chat.Settings) error {
	reply := msg.ReplyToMessage
	hint := func(key string) error {
		return h.sendText(ctx, s.ChatID, h.Texts.Get(key, s.Locale), msg.MessageThreadID)
	}
	result, ok := reply.Poll.surveyClosure()
	if !ok {
		return hint("survey.reply_required")
	}
	if added, err := h.closeAnnualPoll(ctx, *reply.Poll, reply); err != nil {
		return err
	} else if added {
		h.logAdminAction(ctx, s.ChatID, msg.From, "election_recovery", "")
		return nil
	}
	store, ok := h.Outbox.(settingsSurveyStore)
	if !ok {
		return newValidationError("settings survey storage unavailable")
	}
	result.ChatID = s.ChatID
	result.MessageID = reply.MessageID
	added, err := store.CompleteSettingsSurvey(ctx, result)
	if err != nil {
		return err
	}
	if !added {
		return hint("survey.no_change")
	}
	h.logAdminAction(ctx, s.ChatID, msg.From, "survey_recovery", "")
	return nil
}

func (h *UpdateHandler) recoverSurveyDelivery(ctx context.Context, reply *Message, s chat.Settings) (bool, error) {
	store, ok := h.Outbox.(surveyReviewStore)
	if !ok || h.BotID <= 0 || reply.From == nil || reply.From.ID != h.BotID || reply.ForwardOrigin != nil || reply.Date <= 0 || !isGroupChat(reply.Chat) {
		return false, nil
	}
	matched, err := h.matchSurveyDelivery(ctx, store, s.ChatID, reply)
	if err != nil || matched == nil {
		return false, err
	}
	var pollID string
	var closeDate int64
	if reply.Poll != nil {
		pollID, closeDate = reply.Poll.ID, reply.Poll.CloseDate
	}
	return store.ConfirmSurveyDelivery(ctx, s.ChatID, matched.Attempt, reply.MessageID, pollID, closeDate)
}

// A reply cannot resolve two sends with identical content and overlapping timestamps.
func (h *UpdateHandler) matchSurveyDelivery(ctx context.Context, store surveyReviewStore, id common.ChatID, reply *Message) (*surveyIssue, error) {
	const size = 50
	var matched *surveyIssue
	for offset := 0; ; offset += size {
		items, err := readSurveyIssues(ctx, store, id, "", size, offset)
		if err != nil {
			return nil, err
		}
		for i := range items {
			if items[i].matchesReply(reply, h.Texts) {
				if matched != nil {
					return nil, nil
				}
				matched = &items[i]
			}
		}
		if len(items) < size {
			return matched, nil
		}
	}
}

func (item surveyIssue) matchesReply(reply *Message, texts *Texts) bool {
	sent := time.Unix(reply.Date, 0)
	if !item.sameSurveyTopic(*reply) || sent.Before(item.AttemptAt.Add(-5*time.Second)) || sent.After(item.AttemptAt.Add(2*time.Minute)) {
		return false
	}
	if item.summary {
		if reply.Text == nil || reply.Poll != nil {
			return false
		}
		for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
			if *reply.Text == plainCardText(item.summaryText(texts, locale)) {
				return true
			}
		}
		return false
	}
	return item.matchesSetupPoll(reply.Poll, sent)
}

func (item surveyIssue) matchesSetupPoll(p *ElectionPoll, sent time.Time) bool {
	if p == nil || p.ID == "" || p.Kind != "regular" || p.Question != item.Question || p.Anonymous == nil || !*p.Anonymous || p.Multiple != item.Multiple {
		return false
	}
	if p.IsClosed {
		if _, ok := p.surveyClosure(); !ok {
			return false
		}
	}
	if !p.IsClosed || p.CloseDate != 0 {
		deadline := time.Unix(p.CloseDate, 0)
		if deadline.Before(sent.Add(24*time.Hour-2*time.Minute)) || deadline.After(sent.Add(24*time.Hour+5*time.Second)) {
			return false
		}
	}
	options := make([]string, len(p.Options))
	for i, o := range p.Options {
		options[i] = o.Text
	}
	return slices.Equal(item.Options, options)
}
