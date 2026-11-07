package telegram

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
)

func TestCardsAreOptInAndPreserveMultipartContext(t *testing.T) {
	const caption = `<tg-emoji emoji-id="5001">🇫🇷</tg-emoji> <b>A &amp; B</b>`
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		methods = append(methods, method)
		if method == "sendPhoto" || method == "sendAnimation" {
			if err := r.ParseMultipartForm(10 << 20); err != nil {
				t.Error(err)
				return
			}
			if r.FormValue("caption") != caption || r.FormValue("parse_mode") != "HTML" || r.FormValue("message_thread_id") != "7" || !strings.Contains(r.FormValue("reply_markup"), "callback_data") || !strings.Contains(r.FormValue("reply_parameters"), "13") {
				t.Errorf("lost fields: %v", r.MultipartForm.Value)
			}
			field := "photo"
			if method == "sendAnimation" {
				field = "animation"
			}
			file, _, err := r.FormFile(field)
			if err != nil {
				t.Error(err)
			} else {
				defer func() { _ = file.Close() }()
				data, _ := io.ReadAll(file)
				if len(data) == 0 {
					t.Error("empty upload")
				}
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":22}}`))
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	m := &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}
	source := common.ChatID{Value: -1}
	ctx := withCard(context.Background(), m, source, matchcard.Scene{Kind: "result", First: "A", Second: "B", Score: "2 : 1"})
	payload := map[string]any{"chat_id": int64(-1), "text": caption, "message_thread_id": 7, "reply_parameters": map[string]any{"message_id": 13}, "reply_markup": InlineKeyboard{InlineKeyboard: [][]InlineButton{{button("Open", "open")}}}}
	for i := 0; i < 3; i++ {
		if i > 0 {
			_ = chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatVisualCards), true)
		}
		if i == 2 {
			_ = chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatWidgetMotion), true)
		}
		if _, err := h.Client.Call(ctx, "sendMessage", payload); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(methods, ",") != "sendMessage,sendPhoto,sendAnimation" {
		t.Fatal(methods)
	}
}
func TestCardDefiniteRefusalFallsBackButUncertainFailureDoesNot(t *testing.T) {
	for _, code := range []int{400, 0} {
		t.Run(string(rune('a'+code)), func(t *testing.T) {
			var methods []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				methods = append(methods, r.URL.Path)
				if strings.HasSuffix(r.URL.Path, "sendPhoto") {
					if code == 0 {
						_, _ = w.Write([]byte(`invalid`))
						return
					}
					_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"CHAT_SEND_PHOTOS_FORBIDDEN"}`))
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			_ = chats.SetNotifyEnabled(context.Background(), common.ScopeChat, -1, string(common.ChatVisualCards), true)
			m := &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}
			ctx := withCard(context.Background(), m, common.ChatID{Value: -1}, matchcard.Scene{Kind: "result"})
			_, err := h.Client.Call(ctx, "sendMessage", map[string]any{"chat_id": int64(-1), "text": "Body"})
			if code == 400 && (err != nil || len(methods) != 2) {
				t.Fatalf("no safe fallback %v %v", methods, err)
			}
			if code == 0 && (err == nil || len(methods) != 1) {
				t.Fatalf("uncertain send duplicated %v %v", methods, err)
			}
		})
	}
}
func TestAnnualCardUsesBallotYearAndWinnerIdentity(t *testing.T) {
	winner := int64(2)
	scene := electionCard(election.Ballot{Year: 2025, WinnerID: &winner, Candidates: []election.Candidate{{UserID: 1, Name: "Wrong"}, {UserID: 2, Name: "Winner"}}}, common.LocaleEN)
	if scene.Kind != "award" || scene.Year != 2025 || scene.First != "Winner" || !scene.English {
		t.Fatalf("wrong award %+v", scene)
	}
	if candidateAccuracy(election.Candidate{}) != 0 {
		t.Fatal("empty sample must have zero accuracy")
	}
}
func TestMediaCallbackStartsNewMessageAndMiniAppDoesNotLeak(t *testing.T) {
	for _, field := range []string{"photo", "animation", "widget"} {
		raw := json.RawMessage(`{"id":1}`)
		m := &Message{MessageID: 9, Chat: Chat{ID: 42}}
		switch field {
		case "photo":
			m.Photo = raw
		case "animation":
			m.Animation = raw
		default:
			m.Widget = raw
		}
		if target := editTargetFromCallback(&CallbackQuery{Message: m}, common.ChatID{}); target.messageID != nil || target.chatID.Value != 42 {
			t.Fatal("attempted text edit on card")
		}
	}
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	_ = chats.SetNotifyEnabled(context.Background(), common.ScopeChat, -1, string(common.ChatVisualCards), true)
	view := common.MenuView{}
	ctx := context.WithValue(context.Background(), presentationKey{}, &presentation{chatID: 42, menu: &view})
	ctx = withCard(ctx, &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}, common.ChatID{Value: -1}, matchcard.Scene{Kind: "finalists"})
	if _, err := h.Client.Call(ctx, "editMessageText", map[string]any{"chat_id": int64(42), "text": "Preview"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 || len(view.Messages) != 1 || !strings.Contains(string(view.Messages[0]), "data:image/png;base64,") {
		t.Fatal("missing app image or Telegram side effect")
	}
}

func TestPollMediaRefusalRetriesOnlyDefiniteRejections(t *testing.T) {
	for _, description := range []string{"CHAT_SEND_PHOTOS_FORBIDDEN", "unparseable"} {
		t.Run(description, func(t *testing.T) {
			count := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count++
				var fields map[string]any
				_ = json.NewDecoder(r.Body).Decode(&fields)
				if count == 1 {
					if description == "unparseable" {
						_, _ = w.Write([]byte(`invalid`))
					} else {
						_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"CHAT_SEND_PHOTOS_FORBIDDEN"}`))
					}
					return
				}
				if fields["media"] != nil {
					t.Error("media retained on plain poll retry")
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
			}))
			defer server.Close()
			client := NewClient(Config{BaseURL: server.URL, Token: "test"}, server.Client())
			_, err := callPoll(context.Background(), client, map[string]any{"chat_id": -1, "question": "A?", "media": map[string]any{"type": "photo", "media": "https://example.org/card"}})
			if description == "unparseable" && (err == nil || count != 1) {
				t.Fatal("ambiguous poll repeated")
			}
			if description != "unparseable" && (err != nil || count != 2) {
				t.Fatalf("plain retry failed %v", err)
			}
		})
	}
}

func TestMatchResultCardNeverIncludesStandings(t *testing.T) {
	scene := matchResultCard(context.Background(), nil, common.MatchResultNotification{FirstTeam: "A", SecondTeam: "B", Score: "2:1", Standings: []common.StandingNotification{{DisplayName: "Player", Rank: 1, Points: 10}}}, common.LocaleRU)
	if scene.Kind != "result" || len(scene.Entries) != 0 || scene.Winner != 1 {
		t.Fatalf("result contains a ranking: %+v", scene)
	}
}
