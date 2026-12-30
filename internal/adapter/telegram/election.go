package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/widget"
)

type ElectionGateway struct {
	Cards   *CardManager
	Widgets *WidgetManager
	Client  *Client
	Chats   chat.Repository
	Texts   *Texts
}
type ElectionPoll struct {
	Question        string           `json:"question"`
	Kind            string           `json:"type"`
	CloseDate       int64            `json:"close_date"`
	Anonymous       *bool            `json:"is_anonymous"`
	TotalVoterCount *int             `json:"total_voter_count"`
	Multiple        bool             `json:"allows_multiple_answers"`
	ID              string           `json:"id"`
	IsClosed        bool             `json:"is_closed"`
	Options         []ElectionOption `json:"options"`
}
type ElectionOption struct {
	PersistentID string `json:"persistent_id"`
	Text         string `json:"text"`
	VoterCount   *int   `json:"voter_count"`
}

func candidateLabel(i int, c election.Candidate) string {
	return fmt.Sprintf("%c · %s", 'A'+i, truncate(c.Name, 90))
}

// Telegram can display the candidates in any order. Keep the letter with the name.
func (p ElectionPoll) electionCounts(b election.Ballot) ([]int, bool) {
	if p.ID != b.PollID || p.Multiple || len(p.Options) != len(b.Candidates) || len(p.Options) < 2 || len(p.Options) > 3 {
		return nil, false
	}
	result, ok := p.surveyClosure()
	if !ok {
		return nil, false
	}
	byLabel := make(map[string]int, len(result.Options))
	for i, label := range result.Options {
		byLabel[strings.TrimSpace(label)] = result.Counts[i]
	}
	counts := make([]int, len(b.Candidates))
	for i, candidate := range b.Candidates {
		n, found := byLabel[strings.TrimSpace(candidateLabel(i, candidate))]
		if !found {
			return nil, false
		}
		counts[i] = n
	}
	return counts, true
}

func (h *UpdateHandler) closeAnnualPoll(ctx context.Context, p ElectionPoll, reply *Message) (bool, error) {
	if h.Elections == nil || !p.IsClosed || len(p.Options) == 0 || !strings.Contains(p.Options[0].Text, " · ") {
		return false, nil
	}
	b, err := h.Elections.FindByPollID(ctx, p.ID)
	if err != nil || b == nil || b.Closed || b.Finished {
		return false, err
	}
	target := surveyResult{ChatID: b.ChatID, Topic: b.TopicID, MessageID: b.MessageID}
	if reply != nil && (!target.sameSurveyTopic(*reply) || reply.MessageID != target.MessageID) {
		return false, nil
	}
	counts, valid := p.electionCounts(*b)
	if !valid {
		return false, nil
	}
	return h.Elections.CloseBallot(ctx, p.ID, counts)
}

func (g *ElectionGateway) OpenElection(ctx context.Context, settings chat.Settings, b election.Ballot) (string, int64, error) {
	options := make([]map[string]any, len(b.Candidates))
	var lines []string
	for i, c := range b.Candidates {
		options[i] = map[string]any{"text": candidateLabel(i, c)}
		lines = append(lines, g.Texts.Get("election.candidate", settings.Locale, fmt.Sprintf("%c · %s", 'A'+i, escapeHTML(truncate(c.Name, 60))), c.Points, candidateAccuracy(c), c.Exact, c.Podiums))
	}
	duration := 72
	if b.Round == 2 {
		duration = 24
	}
	payload := map[string]any{"chat_id": b.ChatID, "question": g.Texts.Get("election.question", settings.Locale, b.Year), "options": options, "is_anonymous": true, "allows_revoting": true, "allows_multiple_answers": false, "hide_results_until_closes": true, "shuffle_options": true, "close_date": b.Deadline.Unix(), "description": strings.Join(lines, "\n") + "\n\n" + g.Texts.Get("election.description", settings.Locale, duration), "description_parse_mode": "HTML", "protect_content": true}
	if settings.SilentAt(time.Now()) {
		payload["disable_notification"] = true
	}
	if b.TopicID != nil {
		payload["message_thread_id"] = *b.TopicID
	}
	if err := g.electionMedia(ctx, b, payload); err != nil {
		return "", 0, errors.Join(election.ErrNotSent, err)
	}
	raw, err := callPoll(ctx, g.Client, payload)
	if err != nil {
		if deliveryRefused(err) {
			return "", 0, errors.Join(election.ErrNotSent, err)
		}
		return "", 0, err
	}
	if g.Cards != nil {
		g.Cards.rememberMedia(ctx, stringValue(payload["_media_key"]), stringValue(payload["_media_kind"]), raw)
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
	return msg.Poll.ID, msg.MessageID, nil
}
func (g *ElectionGateway) PresentElection(ctx context.Context, settings chat.Settings, b election.Ballot) {
	if _, err := g.Client.Call(ctx, "pinChatMessage", map[string]any{"chat_id": b.ChatID, "message_id": b.MessageID, "disable_notification": true}); err != nil {
		slog.WarnContext(ctx, "pin annual election failed", "reason", common.OperationalFailure(err))
	}
	if g.Widgets != nil {
		view := electionWidgetView(b, settings.Locale, g.Texts)
		_, _, widgetErr := g.Widgets.send(ctx, settings.ChatID, view, map[string]any{"chat_id": b.ChatID, "message_thread_id": b.TopicID, "text": g.Texts.Get("election.question", settings.Locale, b.Year)})
		if widgetErr != nil {
			slog.WarnContext(ctx, "election widget unavailable", "reason", common.OperationalFailure(widgetErr))
		}
	}
}

var errUnverifiedBallot = errors.New("unverified annual election totals")

func (g *ElectionGateway) CloseElection(ctx context.Context, b election.Ballot) ([]int, error) {
	return stopAnnualPoll(ctx, g.Client, b)
}

func stopAnnualPoll(ctx context.Context, client *Client, b election.Ballot) ([]int, error) {
	raw, err := client.Call(ctx, "stopPoll", map[string]any{"chat_id": b.ChatID, "message_id": b.MessageID})
	if err != nil {
		return nil, err
	}
	var p ElectionPoll
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	counts, ok := p.electionCounts(b)
	if !ok {
		return nil, errUnverifiedBallot
	}
	return counts, nil
}
func (g *ElectionGateway) UnpinElection(ctx context.Context, b election.Ballot) {
	unpinPoll(ctx, g.Client, b.ChatID, &b.MessageID)
}
func finalElectionLeaders(b election.Ballot) ([]election.Candidate, bool) {
	if !b.Closed || (b.Round != 1 && b.Round != 2) || len(b.Counts) != len(b.Candidates) || len(b.Counts) < 2 || len(b.Counts) > 3 {
		return nil, false
	}
	for _, n := range b.Counts {
		if n < 0 {
			return nil, false
		}
	}
	leaders := election.Leaders(b)
	if len(leaders) == 1 {
		return leaders, b.WinnerID != nil && leaders[0].UserID == *b.WinnerID
	}
	return leaders, b.WinnerID == nil
}

func (g *ElectionGateway) Supports(kind string) bool { return kind == "telegram.player-year" }
func (g *ElectionGateway) Publish(ctx context.Context, msg common.OutboxMessage) error {
	var b election.Ballot
	if err := json.Unmarshal([]byte(msg.Payload), &b); err != nil {
		return err
	}
	leaders, ok := finalElectionLeaders(b)
	if !ok {
		return fmt.Errorf("unverified annual election result")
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
		lines = append(lines, fmt.Sprintf("%c · %s — %d", 'A'+i, escapeHTML(c.Name), b.Counts[i]))
	}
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
	ctx = withCard(ctx, g.Cards, settings.ChatID, electionCard(b, locale))
	if err := sendToChat(ctx, g.Client, g.Chats, payload); err != nil {
		return err
	}
	g.UnpinElection(ctx, b)
	return nil
}

func electionWidgetView(b election.Ballot, locale common.LocaleCode, texts *Texts) widget.View {
	rows := []widget.Row{}
	for i, c := range b.Candidates {
		row := widget.Row{UserID: c.UserID, Name: c.Name, Rank: i + 1, Points: c.Points, Note: fmt.Sprintf("%.1f/100", c.Score), Correct: c.Correct, Predictions: c.Predictions, Exact: c.Exact, Medals: c.Podiums}
		if b.HasFinalists() {
			row.Name, row.Rank = candidateLabel(i, c), 0
			row.Link = common.TelegramMessageURL(b.ChatID, &b.MessageID, b.TopicID)
			if b.Closed && i < len(b.Counts) {
				row.Note += fmt.Sprintf(" · %d 🗳", b.Counts[i])
			}
		}
		rows = append(rows, row)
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
	id := common.ChatID{Value: b.ChatID}
	prefs, err := g.Cards.Switches.NotifySettings(ctx, common.ScopeChat, b.ChatID)
	if err != nil {
		return err
	}
	mode, err := common.ConfiguredPollMedia(ctx, g.Cards.Switches, id, prefs)
	if err != nil || mode == "NONE" {
		return err
	}
	locale := resolveLocale(ctx, g.Chats, id)
	return g.Cards.attachScene(ctx, payload, electionCard(b, locale), mode == "ANIMATION")
}
