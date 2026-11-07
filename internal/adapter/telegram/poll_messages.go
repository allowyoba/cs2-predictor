package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
)

type PollMessagePublisher struct {
	Client       *Client
	Chats        chat.Repository
	Store        common.PollMessageStore
	Texts        *Texts
	Clock        common.Clock
	MediaBaseURL string
}

var pollMessageKinds = map[string]string{"telegram.ai-forecast": common.PollMessageAI, "telegram.poll-gif": common.PollMessageGIF, "telegram.poll-stream": common.PollMessageStream}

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
	method, payload, err := p.payload(*state, kind)
	if err != nil {
		return err
	}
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
func (p *PollMessagePublisher) payload(state common.PollMessage, kind string) (string, map[string]any, error) {
	payload := map[string]any{"chat_id": state.ChatID.Value}
	if kind == common.PollMessageAI {
		payload["reply_parameters"] = map[string]any{"message_id": state.ReplyID, "allow_sending_without_reply": false}
	}
	if state.TopicID != nil {
		payload["message_thread_id"] = *state.TopicID
	}
	switch kind {
	case common.PollMessageGIF:
		animation, err := pollCardURL(p.MediaBaseURL, state.MatchID, state.Timezone, state.Locale, true)
		if err != nil {
			return "", nil, &common.DiscardedError{Reason: "poll GIF URL unavailable"}
		}
		payload["animation"] = animation
		payload["disable_notification"] = true
		return "sendAnimation", payload, nil
	case common.PollMessageStream:
		line := streamLine(p.Texts, state.Locale, state.StreamLocale, competition.Stream{URL: state.StreamURL, Language: state.StreamLanguage})
		payload["text"] = p.Texts.Get("poll.stream_appeared", state.Locale, line)
		payload["parse_mode"] = "HTML"
		payload["link_preview_options"] = map[string]any{"is_disabled": true}
	default:
		payload["text"] = p.analysis(state)
		payload["parse_mode"] = "HTML"
	}
	return "sendMessage", payload, nil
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
func (p *PollMessagePublisher) analysis(state common.PollMessage) string {
	forecast := state.Forecast
	reason := aiReason(forecast, state.Locale)
	lines := []string{bold(p.Texts.Get("ai.reveal_title", state.Locale)),
		bold(escapeHTML(state.First)) + " " + code(escapeHTML(forecast.Score)) + " " + bold(escapeHTML(state.Second)), escapeHTML(reason)}
	if forecast.Confidence != nil {
		lines = append(lines, p.Texts.Get("ai.confidence", state.Locale, *forecast.Confidence))
	}
	if facts := aiEvidence(forecast.Facts, 3); facts != "" {
		lines = append(lines, bold(p.Texts.Get("ai.facts", state.Locale))+"\n"+facts)
	}
	if missing := aiEvidence(forecast.Missing, 2); missing != "" {
		lines = append(lines, bold(p.Texts.Get("ai.missing", state.Locale))+"\n"+missing)
	}
	lines = append(lines, italic(escapeHTML(forecast.Model)))
	return strings.Join(lines, "\n\n")
}
func aiEvidence(items []string, limit int) string {
	lines := make([]string, 0, min(len(items), limit))
	for _, item := range items[:min(len(items), limit)] {
		lines = append(lines, "• "+escapeHTML(truncate(item, 160)))
	}
	return strings.Join(lines, "\n")
}
func pollCardURL(baseURL string, id common.MatchID, zone string, locale common.LocaleCode, motion bool) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return "", fmt.Errorf("invalid public media URL")
	}
	base.Path = "/api/miniapp/v1/matches/" + id.Value.String() + "/card"
	params := url.Values{"v": {"4"}, "tz": {chat.ZoneOrDefault(zone).String()}}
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
