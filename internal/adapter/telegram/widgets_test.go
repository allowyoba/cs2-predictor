package telegram

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/widget"
	"github.com/google/uuid"
)

type memoryWidgets struct{ sessions map[string]widget.Session }

func (s *memoryWidgets) Save(_ context.Context, v widget.Session) error {
	s.sessions[v.ID] = v
	return nil
}
func (s *memoryWidgets) Sent(_ context.Context, id string, msg int64) error {
	v := s.sessions[id]
	v.MessageID = msg
	s.sessions[id] = v
	return nil
}
func (s *memoryWidgets) Find(_ context.Context, id string) (*widget.Session, error) {
	v, ok := s.sessions[id]
	if !ok {
		return nil, nil
	}
	return &v, nil
}
func widgetFixture(t *testing.T, server *httptest.Server) (*UpdateHandler, *memoryWidgets, *fakeChats) {
	t.Helper()
	h, chats := newTestHandler(t, server)
	store := &memoryWidgets{sessions: map[string]widget.Session{}}
	h.Widgets = &WidgetManager{Client: h.Client, Store: store, Chats: chats, Switches: chats, Authorization: h.Authorization, Scoring: h.Scoring, Clock: h.Clock, Log: slog.Default()}
	return h, store, chats
}
func widgetView() widget.View {
	return widget.View{Kind: "leaderboard", Title: "Board", Panels: []widget.Panel{{Title: "Players", Rows: []widget.Row{{UserID: 1, Name: "Alice", Rank: 1, Points: 10, Predictions: 5, Correct: 3}}}}}
}
func TestWidgetKeepsSpoilersOnSendAndCorrection(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _, chats := widgetFixture(t, server)
	source := common.ChatID{Value: -1}
	ctx := withWidget(t.Context(), h.Widgets, source, widgetView())
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, source.Value, string(common.ChatWidgets), true); err != nil {
		t.Fatal(err)
	}
	caption := "<b>Result</b>\n\n<tg-spoiler>AI &amp; form</tg-spoiler>\n\nBoard"
	body := map[string]any{"chat_id": int64(42), "parse_mode": "HTML", "text": caption}
	if _, err := h.Client.Call(ctx, "sendMessage", body); err != nil {
		t.Fatal(err)
	}
	post := common.PublishedPost{ChatID: 42, MessageID: 6, Media: "widget"}
	if err := publishPost(ctx, h.Client, chats, body, &post); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 3 || (*calls)[0]["__method"] != "sendWidget" || (*calls)[2]["__method"] != "editMessageCaption" {
		t.Fatal("unexpected widget requests")
	}
	for _, index := range []int{0, 2} {
		if (*calls)[index]["caption"] != caption || (*calls)[index]["parse_mode"] != "HTML" {
			t.Error("flattened a private spoiler")
		}
	}
}

func TestWidgetDefaultsOffAndUnsupportedAPIFallsBack(t *testing.T) {
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		methods = append(methods, method)
		w.Header().Set("Content-Type", "application/json")
		if method == "sendWidget" {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":404,"description":"Not Found"}`))
		} else {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":10}}`))
		}
	}))
	defer server.Close()
	h, store, chats := widgetFixture(t, server)
	id := common.ChatID{Value: -1}
	ctx := withWidget(context.Background(), h.Widgets, id, widgetView())
	payload := map[string]any{"chat_id": int64(42), "text": "Fallback"}
	if _, err := h.Client.Call(ctx, "sendMessage", payload); err != nil {
		t.Fatal(err)
	}
	if len(store.sessions) != 0 || strings.Join(methods, ",") != "sendMessage" {
		t.Fatalf("default not off: %v", methods)
	}
	_ = chats.SetNotifyEnabled(context.Background(), common.ScopeChat, -1, string(common.ChatWidgets), true)
	for range 2 {
		if _, err := h.Client.Call(ctx, "sendMessage", payload); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(methods, ",") != "sendMessage,sendWidget,sendMessage,sendMessage" {
		t.Fatalf("fallback/cooldown: %v", methods)
	}
}
func TestWidgetQueriesAreBoundToActorChatMessageAndExpiry(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, store, chats := widgetFixture(t, server)
	_ = chats.SetNotifyEnabled(context.Background(), common.ScopeChat, -1, string(common.ChatWidgets), true)
	h.Widgets.Scoring = &dataScoring{leaderboard: []scoring.UserStanding{{UserID: common.UserID{Value: 1}, DisplayName: "Alice", Points: 20, Predictions: 5, CorrectPredictions: 3}}}
	id := uuid.NewString()
	session := widget.Session{ID: id, SourceChatID: -1, TargetChatID: 42, OwnerID: 42, MessageID: 10, ExpiresAt: h.Clock.Now().Add(time.Hour), View: widgetView()}
	_ = store.Save(context.Background(), session)
	request := func(actor, room, msg int64) (string, error) {
		return h.Widgets.query(context.Background(), &WidgetQuery{From: User{ID: actor}, Chat: &Chat{ID: room}, MessageID: msg, Data: id + "|0|a|0"})
	}
	data, err := request(42, 42, 10)
	if err != nil || !strings.Contains(data, "Alice") {
		t.Fatalf("own widget %s %v", data, err)
	}
	for _, tc := range [][3]int64{{99, 42, 10}, {42, 99, 10}, {42, 42, 11}} {
		if _, err := request(tc[0], tc[1], tc[2]); err == nil {
			t.Fatal("cross-user/chat/message query accepted")
		}
	}
	session.ExpiresAt = h.Clock.Now().Add(-time.Minute)
	_ = store.Save(context.Background(), session)
	if _, err := request(42, 42, 10); err == nil {
		t.Fatal("expired widget accepted")
	}
	session.ExpiresAt = h.Clock.Now().Add(time.Hour)
	_ = store.Save(context.Background(), session)
	_ = chats.SetNotifyEnabled(context.Background(), common.ScopeChat, -1, string(common.ChatWidgets), false)
	if _, err := request(42, 42, 10); err == nil {
		t.Fatal("disabled widget answered")
	}
}
func TestWidgetStateBoundsPaginationAndAnimationData(t *testing.T) {
	rows := []widget.Row{}
	old := 5
	for i := 0; i < 9; i++ {
		rows = append(rows, widget.Row{Name: strings.Repeat("😀<", 100), Rank: i + 1, PreviousRank: &old, Points: 100 - i, Predictions: 10, Correct: 9, Link: "https://t.me/c/1234567890/42", Note: strings.Repeat("д", 100)})
	}
	s := widget.Session{ID: uuid.NewString(), View: widget.View{Kind: "result", Animations: true, Title: strings.Repeat("👑", 100), Panels: []widget.Panel{{Title: "Results", Rows: rows}}}}
	for _, offset := range []int{0, 3, 100000} {
		data, err := widgetState(s, offset, "p", 0)
		if err != nil || len(data) > 1024 {
			t.Fatalf("state bytes %d %v", len(data), err)
		}
		var state compactWidgetState
		if err := json.Unmarshal([]byte(data), &state); err != nil {
			t.Fatal(err)
		}
		if len(state.Rows) != 3 || !state.Animate || state.Rows[0][7] == nil {
			t.Fatalf("state %+v", state)
		}
	}
	if _, err := widgetState(s, 0, "p", 99); err == nil {
		t.Fatal("invalid panel accepted")
	}
}
func TestWidgetSkipsEphemeralAndMiniAppSurfaces(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, store, chats := widgetFixture(t, server)
	_ = chats.SetNotifyEnabled(context.Background(), common.ScopeChat, -1, string(common.ChatWidgets), true)
	for _, surface := range []*presentation{{chatID: -1, userID: 42}, {chatID: 42, userID: 42, menu: &common.MenuView{}}} {
		ctx := context.WithValue(context.Background(), presentationKey{}, surface)
		ctx = withWidget(ctx, h.Widgets, common.ChatID{Value: -1}, widgetView())
		_, handled, err := prepareWidget(ctx, "sendMessage", map[string]any{"chat_id": int64(-1)})
		if err != nil || handled {
			t.Fatalf("unsupported surface: %v", err)
		}
	}
	if len(store.sessions) != 0 {
		t.Fatal("ephemeral/private data captured into widget")
	}
}
func TestWidgetQueryParserRejectsInvalidRequests(t *testing.T) {
	for _, data := range []string{"", "bad|0|p|0", uuid.NewString() + "|-1|p|0", uuid.NewString() + "|0|p|-1", uuid.NewString() + "|0|delete|0", strings.Repeat("x", 65)} {
		_, err := parseWidgetRequest(&WidgetQuery{From: User{ID: 42}, Chat: &Chat{ID: -1}, Data: data})
		if err == nil {
			t.Fatalf("accepted invalid data %q", data)
		}
	}
}

func TestPersonalWidgetResponseUsesActorAndSourceScopeWithoutMutatingSharedState(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, store, chats := widgetFixture(t, server)
	_ = chats.SetNotifyEnabled(context.Background(), common.ScopeChat, -1, string(common.ChatWidgets), true)
	personal := &personalDataScoring{dataScoring: &dataScoring{}, stats: &scoring.UserStanding{UserID: common.UserID{Value: 42}, DisplayName: "Private", Points: 99}}
	h.Widgets.Scoring = personal
	id := uuid.NewString()
	session := widget.Session{ID: id, SourceChatID: -1, TargetChatID: -1, MessageID: 10, ExpiresAt: h.Clock.Now().Add(time.Hour), View: widgetView()}
	_ = store.Save(context.Background(), session)
	data, err := h.Widgets.query(context.Background(), &WidgetQuery{From: User{ID: 42}, Chat: &Chat{ID: -1}, MessageID: 10, Data: id + "|0|mine|0"})
	if err != nil || !strings.Contains(data, "Private") {
		t.Fatalf("private answer %s %v", data, err)
	}
	if personal.userID.Value != 42 || personal.period.ChatID == nil || personal.period.ChatID.Value != -1 {
		t.Fatalf("wrong personal scope: %+v", personal.period)
	}
	if store.sessions[id].View.Kind != "leaderboard" || store.sessions[id].View.Panels[0].Rows[0].Name != "Alice" {
		t.Fatal("private view changed shared snapshot")
	}
}
