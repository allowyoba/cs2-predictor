package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

type PollMessagePublisher struct {
	Client *Client
	Chats  chat.Repository
	Store  common.PollMessageStore
	Texts  *Texts
	Clock  common.Clock
}

var pollMessageKinds = map[string]string{
	"telegram.ai-forecast":   common.PollMessageAI,
	"telegram.poll-gif":      common.PollMessageGIF,
	"telegram.poll-stream":   common.PollMessageStream,
	"telegram.poll-pin":      common.PollMessagePin,
	"telegram.poll-unpin":    common.PollMessageUnpin,
	common.PollScheduleEvent: common.PollMessageSchedule,
}

func (p *PollMessagePublisher) Supports(kind string) bool { return pollMessageKinds[kind] != "" }

func (p *PollMessagePublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.PollMessageNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	id, err := uuid.Parse(n.PollID)
	if err != nil {
		return err
	}
	kind := pollMessageKinds[message.Type]
	if kind == "" {
		return fmt.Errorf("unsupported poll message type")
	}
	if kind == common.PollMessageGIF || kind == common.PollMessageAI {
		return &common.DiscardedError{Reason: "media and AI analysis are included in poll or result"}
	}
	state, err := p.Store.PollMessage(ctx, common.PollID{Value: id}, kind, p.Clock.Now())
	if err != nil {
		return err
	}
	if state == nil {
		return &common.DiscardedError{Reason: "poll reply no longer eligible"}
	}
	if state.MessageID != nil {
		return nil
	}
	if kind == common.PollMessageSchedule {
		return p.publishSchedule(ctx, n, *state)
	}
	if kind == common.PollMessagePin || kind == common.PollMessageUnpin {
		return p.publishPin(ctx, *state, kind)
	}
	method, payload := p.payload(*state)
	raw, err := p.Client.Call(ctx, method, payload)
	if err != nil {
		return p.sendError(ctx, payload, err)
	}
	var sent struct {
		MessageID int64 `json:"message_id"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return err
	}
	if sent.MessageID <= 0 {
		return fmt.Errorf("poll reply response has no message ID")
	}
	return p.Store.MarkPollMessageDelivered(ctx, *state, kind, sent.MessageID)
}
func (p *PollMessagePublisher) payload(state common.PollMessage) (string, map[string]any) {
	payload := map[string]any{"chat_id": state.ChatID.Value}
	if state.TopicID != nil {
		payload["message_thread_id"] = *state.TopicID
	}
	line := streamLine(p.Texts, state.Locale, state.StreamLocale, competition.Stream{URL: state.StreamURL, Language: state.StreamLanguage})
	payload["text"] = p.Texts.Get("poll.stream_appeared", state.Locale, line)
	payload["parse_mode"] = "HTML"
	payload["link_preview_options"] = map[string]any{"is_disabled": true}
	return "sendMessage", payload
}

func (p *PollMessagePublisher) sendError(ctx context.Context, payload map[string]any, err error) error {
	var api *APIError
	if !errors.As(err, &api) {
		return err
	}
	if api.IsReplyUnavailable() || api.IsTopicUnavailable() {
		return &common.DiscardedError{Reason: "original poll or topic is unavailable"}
	}
	if newID, migrated := api.MigratedTo(); migrated {
		oldID := payload["chat_id"].(int64)
		if err := p.Chats.MigrateChatID(ctx, common.ChatID{Value: oldID}, common.ChatID{Value: newID}); err != nil {
			return err
		}
		return api
	}
	return retireChatDestination(ctx, p.Chats, payload, api)
}
func pollCardURL(baseURL string, id common.MatchID, zone string, locale common.LocaleCode, motion bool) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return "", fmt.Errorf("invalid public media URL")
	}
	base.Path = "/api/miniapp/v1/matches/" + id.Value.String() + "/card"
	params := url.Values{"v": {"7"}, "tz": {chat.ZoneOrDefault(zone).String()}}
	if locale.Language() == "en" {
		params.Set("lang", "en")
	}
	if motion {
		params.Set("motion", "1")
	}
	base.RawQuery, base.Fragment = params.Encode(), ""
	return base.String(), nil
}

func aiReason(forecast *common.AIForecast, locale common.LocaleCode) string {
	if locale.Language() == "en" && forecast.ReasonEN != "" {
		return forecast.ReasonEN
	}
	return forecast.Reason
}

func (p *PollMessagePublisher) publishPin(ctx context.Context, state common.PollMessage, kind string) error {
	method := "pinChatMessage"
	if kind == common.PollMessageUnpin {
		method = "unpinChatMessage"
	}
	payload := map[string]any{"chat_id": state.ChatID.Value, "message_id": state.ReplyID}
	if kind == common.PollMessagePin {
		payload["disable_notification"] = true
	}
	_, err := p.Client.Call(ctx, method, payload)
	if err != nil {
		return p.sendError(ctx, payload, err)
	}
	return p.Store.MarkPollMessageDelivered(ctx, state, kind, state.ReplyID)
}
