package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/widget"
	"github.com/google/uuid"
)

type WidgetManager struct {
	Client           *Client
	Store            widget.Store
	Chats            chat.Repository
	Switches         common.NotifySwitchboard
	Authorization    *chat.AuthorizationService
	Scoring          scoring.Repository
	Clock            common.Clock
	Log              *slog.Logger
	mu               sync.Mutex
	unavailableUntil time.Time
}
type widgetIntent struct {
	manager *WidgetManager
	source  common.ChatID
	view    widget.View
}
type widgetIntentKey struct{}

func withWidget(ctx context.Context, manager *WidgetManager, source common.ChatID, view widget.View) context.Context {
	if manager == nil {
		return ctx
	}
	if view.Period.Kind == "" {
		view.Period = scoring.AllTime()
	}
	return context.WithValue(ctx, widgetIntentKey{}, &widgetIntent{manager, source, view})
}
func prepareWidget(ctx context.Context, method string, payload any) (json.RawMessage, bool, error) {
	intent, _ := ctx.Value(widgetIntentKey{}).(*widgetIntent)
	if intent == nil || (method != "sendMessage" && method != "editMessageText") || surfaceFrom(ctx) != nil {
		return nil, false, nil
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return nil, false, nil
	}
	return intent.manager.send(ctx, intent.source, intent.view, m)
}
func (m *WidgetManager) send(ctx context.Context, source common.ChatID, view widget.View, payload map[string]any) (json.RawMessage, bool, error) {
	// Telegram only accepts new widgets in private chats.
	target := chatIDFromPayload(payload)
	if target <= 0 {
		return nil, false, nil
	}
	allowed, err := m.allowed(ctx, source, view)
	if err != nil || !allowed {
		return nil, err != nil, err
	}
	session, state, err := m.prepareSession(ctx, source, target, view)
	if err != nil {
		return nil, true, err
	}
	request := map[string]any{"chat_id": target, "html": widget.HTML, "protect_content": true, "allow_queries": true, "is_shared": false, "chat_data": state}
	setWidgetCaption(request, payload)
	for _, key := range []string{"message_thread_id", "reply_parameters", "reply_markup", "disable_notification"} {
		if value, ok := payload[key]; ok {
			request[key] = value
		}
	}
	raw, err := m.Client.Call(context.WithValue(ctx, widgetIntentKey{}, (*widgetIntent)(nil)), "sendWidget", request)
	if err != nil {
		return m.sendFailure(err, target)
	}

	var sent struct {
		MessageID int64 `json:"message_id"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return nil, true, err
	}
	if sent.MessageID <= 0 {
		return nil, true, fmt.Errorf("missing widget message id")
	}
	if err := m.Store.Sent(ctx, session.ID, sent.MessageID); err != nil {
		m.Log.ErrorContext(ctx, "widget sent but binding could not be saved", "session", session.ID, "error", err)
	}
	return raw, true, nil
}

func setWidgetCaption(fields, payload map[string]any) {
	text := stringValue(payload["text"])
	if payload["parse_mode"] == "HTML" && strings.Contains(text, "<tg-spoiler>") {
		fields["caption"], fields["parse_mode"] = boundedHTMLCaption(text), "HTML"
		return
	}
	fields["caption"] = truncate(plainCardText(text), 900)
	delete(fields, "parse_mode")
}

func (m *WidgetManager) prepareSession(ctx context.Context, source common.ChatID, target int64, view widget.View) (widget.Session, string, error) {
	motion, err := m.Switches.NotifyEnabled(ctx, common.ScopeChat, source.Value, string(common.ChatWidgetMotion))
	if err != nil {
		return widget.Session{}, "", err
	}
	view.Animations = motion
	session := widget.Session{ID: uuid.NewString(), SourceChatID: source.Value, TargetChatID: target, ExpiresAt: m.Clock.Now().Add(30 * 24 * time.Hour), View: view}
	if target > 0 {
		session.OwnerID = target
	}
	state, err := widgetState(session, 0, view.Order, 0)
	if err != nil {
		return widget.Session{}, "", err
	}
	return session, state, m.Store.Save(ctx, session)
}

func refreshWidgetData(ctx context.Context, client *Client, intent *widgetIntent, post common.PublishedPost) error {
	state := ""
	if intent != nil {
		m := intent.manager
		allowed, err := m.allowed(ctx, intent.source, intent.view)
		if err != nil {
			return err
		}
		if allowed {
			session, data, err := m.prepareSession(ctx, intent.source, post.ChatID, intent.view)
			if err != nil {
				return err
			}
			if err := m.Store.Sent(ctx, session.ID, post.MessageID); err != nil {
				return err
			}
			state = data
		}
	}
	_, err := client.Call(ctx, "editMessageWidgetData", map[string]any{"chat_id": post.ChatID, "message_id": post.MessageID, "chat_data": state})
	var api *APIError
	if errors.As(err, &api) && api.IsNotModified() {
		return nil
	}
	return err
}
func widgetUnsupported(err *APIError) bool {
	text := strings.ToLower(err.Message)
	return err.ErrorCode == 404 || strings.Contains(text, "input_media_widget_not_allowed") || strings.Contains(text, "chat_send_photos_forbidden") || strings.Contains(text, "input_media_widget_too_large") || strings.Contains(text, "method not found")
}

type WidgetQuery struct {
	ID        string `json:"id"`
	From      User   `json:"from"`
	Chat      *Chat  `json:"chat"`
	MessageID int64  `json:"message_id"`
	Data      string `json:"data"`
}

func (h *UpdateHandler) widgetQuery(ctx context.Context, q *WidgetQuery) error {
	if h.Widgets == nil {
		return nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	data, err := h.Widgets.query(queryCtx, q)
	cancel()
	if err != nil {
		h.Log.Warn("widget query rejected", "error", err)
		data = `{"e":"Unavailable. Open the original menu."}`
	}
	_, answerErr := h.Client.Call(ctx, "answerWidgetQuery", map[string]any{"widget_query_id": q.ID, "data": data})
	return answerErr
}

type widgetRequest struct {
	id     string
	offset int
	order  string
	panel  int
}

func parseWidgetRequest(q *WidgetQuery) (widgetRequest, error) {
	var r widgetRequest
	if len(q.Data) > 64 || q.Chat == nil || q.From.ID <= 0 {
		return r, chat.ErrAccessDenied
	}
	parts := strings.Split(q.Data, "|")
	if len(parts) != 4 {
		return r, fmt.Errorf("invalid widget request")
	}
	if _, err := uuid.Parse(parts[0]); err != nil {
		return r, err
	}
	r.id = parts[0]
	r.order = parts[2]
	var err error
	r.offset, err = strconv.Atoi(parts[1])
	if err != nil || r.offset < 0 || r.offset > 100000 {
		return r, fmt.Errorf("invalid widget offset")
	}
	r.panel, err = strconv.Atoi(parts[3])
	if err != nil || r.panel < 0 {
		return r, fmt.Errorf("invalid widget panel")
	}
	switch r.order {
	case "p", "a", "m", "n", "mine":
	default:
		return r, fmt.Errorf("invalid widget sorting")
	}
	return r, nil
}
func (m *WidgetManager) authorize(ctx context.Context, s *widget.Session, q *WidgetQuery) error {
	if s == nil || !s.ExpiresAt.After(m.Clock.Now()) || s.TargetChatID != q.Chat.ID || s.MessageID != q.MessageID || s.MessageID <= 0 || (s.OwnerID != 0 && s.OwnerID != q.From.ID) {
		return chat.ErrAccessDenied
	}
	if m.Authorization == nil || m.Switches == nil {
		return chat.ErrAccessDenied
	}
	on, err := m.Switches.NotifyEnabled(ctx, common.ScopeChat, s.SourceChatID, string(common.ChatWidgets))
	if err != nil {
		return err
	}
	if !on {
		return chat.ErrAccessDenied
	}
	member, err := m.Authorization.IsMember(ctx, common.ChatID{Value: s.SourceChatID}, common.UserID{Value: q.From.ID})
	if err != nil {
		return err
	}
	if !member {
		return chat.ErrAccessDenied
	}
	return nil
}
func (m *WidgetManager) query(ctx context.Context, q *WidgetQuery) (string, error) {
	request, err := parseWidgetRequest(q)
	if err != nil {
		return "", err
	}
	s, err := m.Store.Find(ctx, request.id)
	if err != nil {
		return "", err
	}
	if err := m.authorize(ctx, s, q); err != nil {
		return "", err
	}
	s.View.Animations, err = m.Switches.NotifyEnabled(ctx, common.ScopeChat, s.SourceChatID, string(common.ChatWidgetMotion))
	if err != nil {
		return "", err
	}
	if request.order == "mine" {
		return m.personal(ctx, *s, q.From.ID)
	}
	if s.View.Kind == "leaderboard" {
		if err := m.refreshLeaderboard(ctx, s); err != nil {
			return "", err
		}
	}
	return widgetState(*s, request.offset, request.order, request.panel)
}
func (m *WidgetManager) personal(ctx context.Context, s widget.Session, userID int64) (string, error) {
	personal, ok := m.Scoring.(scoring.PersonalRepository)
	if !ok {
		return "", fmt.Errorf("personal scoring unavailable")
	}
	id := common.ChatID{Value: s.SourceChatID}
	stats, err := personal.UserStats(ctx, common.UserID{Value: userID}, s.View.Period.ForChat(&id))
	if err != nil {
		return "", err
	}
	rows := []widget.Row{}
	if stats != nil {
		rows = append(rows, standingWidgetRow(*stats))
	}
	s.View.Kind = "personal"
	s.View.Title = "👤"
	s.View.Panels = []widget.Panel{{Title: "👤", Rows: rows}}
	return widgetState(s, 0, "p", 0)
}
func standingWidgetRow(s scoring.UserStanding) widget.Row {
	return widget.Row{Note: aiWidgetNote(s.AI), UserID: s.UserID.Value, Name: s.DisplayName, Rank: s.Rank, PreviousRank: s.PreviousRank, Points: s.Points, Correct: s.CorrectPredictions, Predictions: s.Predictions, Exact: s.ExactPredictions, Medals: s.GoldMedals + s.SilverMedals + s.BronzeMedals}
}
func standingWidgetRows(rows []scoring.UserStanding) []widget.Row {
	out := make([]widget.Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, standingWidgetRow(row))
	}
	return out
}

type compactWidgetState struct {
	Key     string   `json:"k"`
	Header  string   `json:"h"`
	Kind    string   `json:"c"`
	Panels  []string `json:"t"`
	Panel   int      `json:"i"`
	Offset  int      `json:"p"`
	Total   int      `json:"n"`
	Sort    string   `json:"s"`
	Animate bool     `json:"a"`
	Rows    [][]any  `json:"r"`
}

func widgetState(s widget.Session, offset int, order string, panel int) (string, error) {
	if panel >= len(s.View.Panels) {
		return "", fmt.Errorf("invalid widget panel")
	}
	if order == "" {
		order = "p"
	}
	rows := append([]widget.Row(nil), s.View.Panels[panel].Rows...)
	rows = orderWidgetRows(rows, order)
	if len(rows) > 0 && offset >= len(rows) {
		offset = (len(rows) - 1) / 3 * 3
	}
	state := compactWidgetState{Key: s.ID, Header: truncate(s.View.Title, 24), Kind: s.View.Kind, Panel: panel, Offset: offset, Total: len(rows), Sort: order, Animate: s.View.Animations, Rows: [][]any{}}
	for _, p := range s.View.Panels {
		state.Panels = append(state.Panels, truncate(p.Title, 14))
	}
	for _, row := range rows[min(offset, len(rows)):min(offset+3, len(rows))] {
		link := row.Link
		if len(link) > 120 {
			link = ""
		}
		state.Rows = append(state.Rows, []any{truncate(row.Name, 32), row.Rank, row.Points, row.Correct, row.Predictions, row.Exact, row.Medals, row.PreviousRank, link, truncate(row.Note, 20)})
	}
	data, err := marshalWidgetState(state)
	if err != nil {
		return "", err
	}
	if len(data) > 1024 {
		for _, r := range state.Rows {
			r[8] = ""
			r[9] = ""
			r[0] = truncate(r[0].(string), 16)
		}
		state.Header = truncate(state.Header, 12)
		data, err = marshalWidgetState(state)
	}
	if len(data) > 1024 {
		return "", fmt.Errorf("widget state exceeds 1024 bytes")
	}
	return data, err
}
func marshalWidgetState(s compactWidgetState) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(s)
	return strings.TrimSpace(b.String()), err
}
func orderWidgetRows(rows []widget.Row, order string) []widget.Row {
	if order == "p" {
		return rows
	}
	standings := make([]scoring.UserStanding, len(rows))
	byID := map[int64]widget.Row{}
	for i, row := range rows {
		key := int64(i + 1)
		byID[key] = row
		standings[i] = scoring.UserStanding{UserID: common.UserID{Value: key}, Points: row.Points, CorrectPredictions: row.Correct, Predictions: row.Predictions, GoldMedals: row.Medals}
	}
	mode := map[string]scoring.StandingOrder{"a": scoring.OrderAccuracy, "m": scoring.OrderMedals, "n": scoring.OrderPredictions}[order]
	sorted := scoring.OrderStandings(standings, mode)
	for i, s := range sorted {
		rows[i] = byID[s.UserID.Value]
		rows[i].Rank = s.Rank
		rows[i].PreviousRank = nil
	}
	return rows
}

func (m *WidgetManager) allowed(ctx context.Context, source common.ChatID, view widget.View) (bool, error) {
	if m.Store == nil || m.Switches == nil {
		return false, nil
	}
	on, err := m.Switches.NotifyEnabled(ctx, common.ScopeChat, source.Value, string(common.ChatWidgets))
	if err != nil {
		return false, err
	}
	if !on {
		return false, nil
	}
	m.mu.Lock()
	unavailable := m.Clock.Now().Before(m.unavailableUntil)
	m.mu.Unlock()
	if unavailable {
		return false, nil
	}
	if err := widget.ValidateHTML(); err != nil {
		return false, err
	}
	for _, panel := range view.Panels {
		if len(panel.Rows) > 1000 {
			return false, nil
		}
	}

	return true, nil
}

func (m *WidgetManager) sendFailure(err error, target int64) (json.RawMessage, bool, error) {
	var api *APIError
	if !errors.As(err, &api) || !widgetUnsupported(api) {
		return nil, true, err
	}
	if api.ErrorCode == 404 {
		m.mu.Lock()
		m.unavailableUntil = m.Clock.Now().Add(10 * time.Minute)
		m.mu.Unlock()
	}
	m.Log.Warn("widget unavailable, using normal message", "chatId", target, "error", err)
	return nil, false, nil
}

func (m *WidgetManager) refreshLeaderboard(ctx context.Context, s *widget.Session) error {
	if m.Scoring == nil {
		return fmt.Errorf("scoring unavailable")
	}
	policy, err := chatOddsPolicy(ctx, m.Chats, s.SourceChatID)
	if err != nil {
		return err
	}
	if !policy.ShowStandard() {
		return fmt.Errorf("ranking selection changed; reopen statistics")
	}
	rows, err := m.Scoring.Leaderboard(ctx, common.ChatID{Value: s.SourceChatID}, s.View.Period)
	if err != nil {
		return err
	}
	filtered := []scoring.UserStanding{}
	for _, row := range rows {
		if row.Predictions >= s.View.MinPredictions {
			filtered = append(filtered, row)
		}
	}
	if len(filtered) > 1000 {
		return fmt.Errorf("open full ranking")
	}
	if len(s.View.Panels) == 0 {
		return fmt.Errorf("invalid widget panels")
	}
	s.View.Panels = standingWidgetPanels(s.View.Panels[0].Title, filtered)
	if policy.ShowOdds() {
		if reader, ok := m.Chats.(oddsPeriodReader); ok {
			rows, err := reader.OddsLeaderboardPeriod(ctx, common.ChatID{Value: s.SourceChatID}, s.View.Period)
			if err != nil {
				return err
			}
			s.View.Panels = appendOddsPanel(s.View.Panels, oddsRankingTitle(s.View.Locale), rows[:min(5, len(rows))])
		}
	}

	return nil
}

func aiWidgetNote(c *common.AIComparison) string {
	if c == nil {
		return ""
	}
	return "🤖± " + aiDifference(c)
}
func aiWidgetPanel(summary *common.AIComparison) []widget.Panel {
	if summary == nil {
		return nil
	}
	return []widget.Panel{{Title: "🤖 AI", Rows: []widget.Row{{Name: "🤖 AI", Points: summary.Points, Exact: summary.Exact, Correct: summary.Correct, Predictions: summary.Predictions}}}}
}
func standingWidgetPanels(title string, rows []scoring.UserStanding) []widget.Panel {
	panels := []widget.Panel{{Title: title, Rows: standingWidgetRows(rows)}}
	for _, row := range rows {
		if row.AI != nil {
			return append(panels, aiWidgetPanel(row.AI)...)
		}
	}
	return panels
}
