package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
)

const pollSchedulePrefix = "schedule:poll:"

func editPollButtons(ctx context.Context, client *Client, chatID, messageID int64, buttons [][]InlineButton) (json.RawMessage, error) {
	return client.Call(ctx, "editMessageReplyMarkup", map[string]any{
		"chat_id": chatID, "message_id": messageID, "reply_markup": InlineKeyboard{InlineKeyboard: buttons},
	})
}

func (p *PollMessagePublisher) publishSchedule(ctx context.Context, target common.PollMessageNotification, state common.PollMessage) error {
	if target.ChatID >= 0 || state.ChatID.Value != target.ChatID || state.PollID.Value.String() != target.PollID || state.ReplyID <= 0 || state.TelegramPollID == "" {
		return &common.DiscardedError{Reason: "poll destination changed"}
	}
	rows := [][]InlineButton{}
	if !state.VotingClosed {
		label := pollScheduleText(p.Texts, state, false)
		rows = append(rows, []InlineButton{button(label, pollSchedulePrefix+state.PollID.Value.String())})
	}
	_, err := editPollButtons(ctx, p.Client, state.ChatID.Value, state.ReplyID, rows)
	var api *APIError
	if err != nil && (!errors.As(err, &api) || !api.IsNotModified()) {
		return pollCheckError(err)
	}
	return p.Store.MarkPollMessageDelivered(ctx, state, common.PollMessageSchedule, state.ReplyID)
}

func pollScheduleText(texts *Texts, state common.PollMessage, detail bool) string {
	if state.VotingClosed {
		return texts.Get("poll.schedule_closed", state.Locale)
	}
	if state.ScheduledAt == nil {
		return texts.Get(ternary(detail, "poll.schedule_pending_detail", "poll.schedule_pending"), state.Locale)
	}
	local := state.ScheduledAt.In(chat.ZoneOrDefault(state.Timezone))
	when := local.Format("02.01 15:04 MST")
	if state.Locale.Language() == "en" {
		when = local.Format("02 Jan 15:04 MST")
	} else {
		when = strings.Replace(when, " MSK", " МСК", 1)
	}
	key := ternary(state.MatchStatus == string(competition.MatchPostponed), "poll.schedule_tentative", "poll.schedule_moved")
	if detail {
		key += "_detail"
	}
	return texts.Get(key, state.Locale, when)
}

func (m *Message) ownGroupPoll(botID, chatID int64) bool {
	return m != nil && m.Poll != nil && m.MessageID > 0 && m.From != nil && botID > 0 && m.From.ID == botID &&
		m.ForwardOrigin == nil && m.EphemeralMessageID == nil && isGroupChat(m.Chat) && m.Chat.ID == chatID
}

func routePollSchedule(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, _ replyTarget, settings chat.Settings, data string) (bool, error) {
	m := cb.Message
	id, err := uuid.Parse(strings.TrimPrefix(data, pollSchedulePrefix))
	if err != nil || h.PollMessages == nil || !m.ownGroupPoll(h.BotID, settings.ChatID.Value) {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	state, err := h.PollMessages.PollMessage(ctx, common.PollID{Value: id}, common.PollMessageSchedule, h.Clock.Now())
	if err != nil {
		return false, err
	}
	if state == nil || state.PollID.Value != id || !m.inGroupTopic(state.ChatID.Value, state.TopicID) || state.ReplyID != m.MessageID ||
		state.TelegramPollID == "" || m.Poll.ID != state.TelegramPollID {
		return true, h.expiredButton(ctx, cb.ID, settings.Locale)
	}
	if m.Poll.IsClosed {
		return true, h.alert(ctx, cb.ID, h.Texts.Get("poll.schedule_closed", state.Locale))
	}
	return true, h.alert(ctx, cb.ID, pollScheduleText(h.Texts, *state, true))
}
