package telegram

import (
	"context"
	"strings"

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
	hint := func(key string) error {
		return h.sendText(ctx, s.ChatID, h.Texts.Get(key, s.Locale), msg.MessageThreadID)
	}
	if reply == nil || reply.Chat.ID != s.ChatID.Value || reply.MessageID <= 0 || reply.Poll == nil {
		return hint("survey.reply_required")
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
