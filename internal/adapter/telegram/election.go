package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
	"cs2predictor/internal/platform/widget"
)

type ElectionGateway struct {
	Cards   *CardManager
	Widgets *WidgetManager
	Client  *Client
	Chats   chat.Repository
	Texts   *Texts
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
		lines = append(lines, g.Texts.Get("election.candidate", settings.Locale, fmt.Sprintf("%c · %s", 'A'+i, escapeHTML(truncate(c.Name, 60))), c.Points, candidateAccuracy(c), c.Exact, c.Podiums))
	}
	duration := 72
	if b.Round == 2 {
		duration = 24
	}
	payload := map[string]any{"chat_id": b.ChatID, "question": g.Texts.Get("election.question", settings.Locale, b.Year), "options": options, "is_anonymous": true, "allows_multiple_answers": false, "hide_results_until_closes": true, "shuffle_options": true, "close_date": b.Deadline.Unix(), "description": strings.Join(lines, "\n") + "\n\n" + g.Texts.Get("election.description", settings.Locale, duration), "description_parse_mode": "HTML", "protect_content": true}
	if b.TopicID != nil {
		payload["message_thread_id"] = *b.TopicID
	}
	if err := g.electionMedia(ctx, b, payload); err != nil {
		return "", 0, err
	}
	raw, err := callPoll(ctx, g.Client, payload)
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
	g.sendElectionGIF(ctx, b, settings.Locale, msg.MessageID)
	if _, err := g.Client.Call(ctx, "pinChatMessage", map[string]any{"chat_id": b.ChatID, "message_id": msg.MessageID, "disable_notification": true}); err != nil {
		slog.WarnContext(ctx, "pin annual election failed", "chatId", b.ChatID, "error", err)
	}
	if g.Widgets != nil {
		view := electionWidgetView(b, settings.Locale, g.Texts)
		for i := range view.Panels[0].Rows {
			view.Panels[0].Rows[i].Link = common.TelegramMessageURL(b.ChatID, &msg.MessageID, b.TopicID)
		}
		_, _, widgetErr := g.Widgets.send(ctx, settings.ChatID, view, map[string]any{"chat_id": b.ChatID, "message_thread_id": b.TopicID, "text": g.Texts.Get("election.question", settings.Locale, b.Year)})
		if widgetErr != nil {
			slog.WarnContext(ctx, "election widget unavailable", "error", widgetErr)
		}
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
	ctx = withWidget(ctx, g.Widgets, settings.ChatID, electionWidgetView(b, locale, g.Texts))
	if b.WinnerID != nil {
		ctx = withCard(ctx, g.Cards, settings.ChatID, electionCard(b, locale))
	}
	if err := sendToChat(ctx, g.Client, g.Chats, payload); err != nil {
		return err
	}
	g.UnpinElection(ctx, b)
	return nil
}

func electionWidgetView(b election.Ballot, locale common.LocaleCode, texts *Texts) widget.View {
	rows := []widget.Row{}
	for i, c := range b.Candidates {
		rows = append(rows, widget.Row{UserID: c.UserID, Name: c.Name, Rank: i + 1, Points: c.Points, Note: fmt.Sprintf("%.1f/100", c.Score), Correct: c.Correct, Predictions: c.Predictions, Exact: c.Exact, Medals: c.Podiums})
	}
	return widget.View{Kind: "election", Title: texts.Get("election.question", locale, b.Year), Locale: string(locale), Period: scoring.ForYear(b.Year), Panels: []widget.Panel{{Title: texts.Get("rich.participant", locale), Rows: rows}}}
}

func candidateAccuracy(c election.Candidate) int {
	if c.Predictions <= 0 {
		return 0
	}
	return c.Correct * 100 / c.Predictions
}
func (g *ElectionGateway) electionMedia(ctx context.Context, b election.Ballot, payload map[string]any) error {
	if g.Cards == nil || g.Cards.Switches == nil {
		return nil
	}
	on, err := g.Cards.Switches.NotifyEnabled(ctx, common.ScopeChat, b.ChatID, string(common.ChatPollMedia))
	if err != nil || !on {
		return err
	}
	motion, err := g.Cards.Switches.NotifyEnabled(ctx, common.ScopeChat, b.ChatID, string(common.ChatWidgetMotion))
	if err != nil {
		return err
	}
	nativeMP4, err := g.Cards.Switches.NotifyEnabled(ctx, common.ScopeChat, b.ChatID, string(common.ChatPollMP4))
	if err != nil {
		return err
	}
	if motion && !nativeMP4 {
		return nil
	}
	locale := resolveLocale(ctx, g.Chats, common.ChatID{Value: b.ChatID})
	media, err := matchcard.DefaultRenderer.Render(ctx, electionCard(b, locale), motion)
	if err != nil {
		return nil
	}
	kind := "photo"
	if media.MIME == "image/gif" {
		kind = "animation"
	}
	payload["media"] = map[string]any{"type": kind, "media": "attach://election_card"}
	payload["election_card"] = inputFile{Name: media.Filename, Data: media.Data}
	return nil
}

func (g *ElectionGateway) sendElectionGIF(ctx context.Context, b election.Ballot, locale common.LocaleCode, messageID int64) {
	if g.Cards == nil || g.Cards.Switches == nil {
		return
	}
	prefs, err := g.Cards.Switches.NotifySettings(ctx, common.ScopeChat, b.ChatID)
	if err != nil || !prefs[string(common.ChatPollMedia)] || !prefs[string(common.ChatWidgetMotion)] || prefs[string(common.ChatPollMP4)] {
		return
	}
	mediaCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	media, err := matchcard.DefaultRenderer.Render(mediaCtx, electionCard(b, locale), true)
	if err != nil {
		slog.WarnContext(ctx, "annual poll GIF unavailable", "error", err)
		return
	}
	payload := map[string]any{"chat_id": b.ChatID, "animation": inputFile{Name: media.Filename, Data: media.Data}, "reply_parameters": map[string]any{"message_id": messageID, "allow_sending_without_reply": false}}
	if b.TopicID != nil {
		payload["message_thread_id"] = *b.TopicID
	}
	if _, err := g.Client.Call(ctx, "sendAnimation", payload); err != nil {
		slog.WarnContext(ctx, "annual poll GIF send failed", "error", err)
	}
}
