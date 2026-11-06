package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/platform/common"
)

type ElectionGateway struct {
	Client *Client
	Chats  chat.Repository
	Texts  *Texts
}
type ElectionPoll struct {
	ID       string           `json:"id"`
	IsClosed bool             `json:"is_closed"`
	Options  []ElectionOption `json:"options"`
}
type ElectionOption struct {
	VoterCount int `json:"voter_count"`
}

func (p ElectionPoll) Counts() []int {
	out := make([]int, len(p.Options))
	for i, o := range p.Options {
		out[i] = o.VoterCount
	}
	return out
}

func (g *ElectionGateway) OpenElection(ctx context.Context, settings chat.Settings, b election.Ballot) (string, int64, error) {
	options := make([]map[string]any, len(b.Candidates))
	var lines []string
	for i, c := range b.Candidates {
		options[i] = map[string]any{"text": fmt.Sprintf("%c · %s", 'A'+i, truncate(c.Name, 90))}
		lines = append(lines, g.Texts.Get("election.candidate", settings.Locale, fmt.Sprintf("%c · %s", 'A'+i, escapeHTML(truncate(c.Name, 60))), c.Points, c.Correct*100/c.Predictions, c.Exact, c.Podiums))
	}
	duration := 72
	if b.Round == 2 {
		duration = 24
	}
	payload := map[string]any{"chat_id": b.ChatID, "question": g.Texts.Get("election.question", settings.Locale, b.Year), "options": options, "is_anonymous": true, "allows_multiple_answers": false, "hide_results_until_closes": true, "shuffle_options": true, "close_date": b.Deadline.Unix(), "description": strings.Join(lines, "\n") + "\n\n" + g.Texts.Get("election.description", settings.Locale, duration), "description_parse_mode": "HTML", "protect_content": true}
	if b.TopicID != nil {
		payload["message_thread_id"] = *b.TopicID
	}
	raw, err := g.Client.Call(ctx, "sendPoll", payload)
	if err != nil {
		return "", 0, err
	}
	var msg struct {
		MessageID int64        `json:"message_id"`
		Poll      ElectionPoll `json:"poll"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return "", 0, err
	}
	if msg.MessageID == 0 || msg.Poll.ID == "" {
		return "", 0, fmt.Errorf("missing election poll identifiers")
	}
	if _, err := g.Client.Call(ctx, "pinChatMessage", map[string]any{"chat_id": b.ChatID, "message_id": msg.MessageID, "disable_notification": true}); err != nil {
		slog.WarnContext(ctx, "pin annual election failed", "chatId", b.ChatID, "error", err)
	}
	return msg.Poll.ID, msg.MessageID, nil
}
func (g *ElectionGateway) CloseElection(ctx context.Context, b election.Ballot) ([]int, error) {
	raw, err := g.Client.Call(ctx, "stopPoll", map[string]any{"chat_id": b.ChatID, "message_id": b.MessageID})
	if err != nil {
		return nil, err
	}
	var p ElectionPoll
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return p.Counts(), nil
}
func (g *ElectionGateway) UnpinElection(ctx context.Context, b election.Ballot) {
	unpinPoll(ctx, g.Client, b.ChatID, &b.MessageID)
}
func (g *ElectionGateway) Supports(kind string) bool { return kind == "telegram.player-year" }
func (g *ElectionGateway) Publish(ctx context.Context, msg common.OutboxMessage) error {
	var b election.Ballot
	if err := json.Unmarshal([]byte(msg.Payload), &b); err != nil {
		return err
	}
	settings, err := g.Chats.Find(ctx, common.ChatID{Value: b.ChatID})
	if err != nil {
		return err
	}
	if settings == nil {
		return nil
	}
	locale := settings.Locale
	lines := []string{bold(g.Texts.Get("election.question", locale, b.Year))}
	for i, c := range b.Candidates {
		votes := 0
		if i < len(b.Counts) {
			votes = b.Counts[i]
		}
		lines = append(lines, fmt.Sprintf("%s — %d", escapeHTML(c.Name), votes))
	}
	leaders := election.Leaders(b)
	switch {
	case b.WinnerID != nil:
		lines = append(lines, "", g.Texts.Get("election.winner", locale, escapeHTML(leaders[0].Name), b.Year))
	case len(leaders) == 0:
		lines = append(lines, "", g.Texts.Get("election.no_votes", locale))
	case b.Round == 1:
		lines = append(lines, "", g.Texts.Get("election.runoff", locale))
	default:
		lines = append(lines, "", g.Texts.Get("election.tie", locale))
	}
	payload := map[string]any{"chat_id": b.ChatID, "text": strings.Join(lines, "\n"), "parse_mode": "HTML"}
	if b.TopicID != nil {
		payload["message_thread_id"] = *b.TopicID
	}
	if err := sendToChat(ctx, g.Client, g.Chats, payload); err != nil {
		return err
	}
	g.UnpinElection(ctx, b)
	return nil
}
