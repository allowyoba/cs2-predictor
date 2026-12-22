package telegram

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
)

func TestCardPreferenceIndependentOfStandingsLayout(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		event, major, animated, disabled bool
		mode                             chat.EventTableMode
		visibility                       chat.ResultListVisibility
		method                           string
	}{
		{name: "folded", visibility: chat.ResultListsHidden, method: "sendPhoto"},
		{name: "folded with opt out", visibility: chat.ResultListsHidden, disabled: true, method: "sendMessage"},
		{name: "major with animation", major: true, animated: true, method: "sendAnimation"},
		{name: "major with folded general board", major: true, visibility: chat.ResultListsMajorFinalOpen, method: "sendPhoto"},
		{name: "compact tournament", event: true, mode: chat.EventTableCompact, method: "sendPhoto"},
		{name: "compact tournament with opt out", event: true, mode: chat.EventTableCompact, disabled: true, method: "sendMessage"},
		{name: "hidden tournament", event: true, mode: chat.EventTableCompact, visibility: chat.ResultListsHidden, method: "sendMessage"},
		{name: "only final visible", event: true, major: true, visibility: chat.ResultListsMajorFinalOpen, method: "sendPhoto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/unpinChatMessage") {
					_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
					return
				}
				sent.Add(1)
				method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
				if method != tc.method {
					t.Errorf("want %s, got %s", tc.method, method)
				}
				var text string
				if method == "sendMessage" {
					var msg struct {
						Text  string `json:"text"`
						Topic int64  `json:"message_thread_id"`
					}
					if json.NewDecoder(r.Body).Decode(&msg) != nil || msg.Topic != 7 {
						t.Error("lost message or topic")
					}
					text = msg.Text
				} else {
					if err := r.ParseMultipartForm(8 << 20); err != nil {
						t.Error("expected media")
						return
					}
					name, magic := "photo", "\x89PNG"
					if tc.animated {
						name, magic = "animation", "GIF89a"
					}
					file, _, err := r.FormFile(name)
					if err != nil {
						t.Error("expected attachment")
						return
					}
					defer func() { _ = file.Close() }()
					data, err := io.ReadAll(file)
					if err != nil || !bytes.HasPrefix(data, []byte(magic)) {
						t.Error("wrong media bytes")
					}
					text = r.FormValue("caption")
					if r.FormValue("message_thread_id") != "7" || r.FormValue("parse_mode") != "HTML" {
						t.Error("lost caption or topic")
					}
					if (!tc.event || tc.mode == chat.EventTableCompact) && r.FormValue("reply_markup") == "" {
						t.Error("lost navigation")
					}
					if !tc.event && !strings.Contains(r.FormValue("reply_parameters"), "13") {
						t.Error("lost reply")
					}
				}
				if tc.visibility != chat.ResultListsOpen {
					open, folded, ok := strings.Cut(text, "<blockquote expandable><tg-spoiler>")
					if !ok || strings.Contains(open, "PrivateRow") || !strings.Contains(folded, "PrivateRow") {
						t.Error("lost hidden standings")
					}
				}
				_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":19}}`)
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			ctx := t.Context()
			id := common.ChatID{Value: -1}
			_, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, ResultPlainText: true, ResultListVisibility: tc.visibility, EventTableMode: tc.mode})
			if err != nil {
				t.Fatal(err)
			}
			if tc.disabled {
				_ = chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatVisualCards), false)
			}
			if tc.animated {
				_ = chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatWidgetMotion), true)
			}
			cards := &CardManager{Client: h.Client, Switches: chats, Log: h.Log}
			topic, reply := int64(7), int64(13)
			n := common.MatchResultNotification{ChatID: id.Value, TopicID: &topic, ReplyToMessageID: &reply, EventID: common.NewEventID().Value.String(), EventName: "Cup", FirstTeam: "One", SecondTeam: "Two", Score: "2:1", Format: "BO3", MajorFinal: tc.major, Standings: []common.StandingNotification{{Rank: 1, DisplayName: "PrivateRow", Points: 7}}}
			if tc.major {
				n.FinalStandings = []common.StandingNotification{{Rank: 1, DisplayName: "FinalRow", Points: 3}}
			}
			var pub common.OutboxPublisher
			var body []byte
			if tc.event {
				p := NewEventFinishedPublisher(h.Client, chats, h.Texts)
				p.Cards = cards
				pub = p
				body, err = json.Marshal(common.EventFinishedNotification{ChatID: n.ChatID, TopicID: &topic, EventID: n.EventID, EventName: "Cup", MajorFinal: tc.major, Standings: n.Standings, FinalStandings: n.FinalStandings})
			} else {
				p := NewMatchResultPublisher(h.Client, chats, h.Texts, "")
				p.Cards = cards
				pub = p
				body, err = json.Marshal(n)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := pub.Publish(ctx, common.OutboxMessage{Payload: string(body)}); err != nil {
				t.Fatal(err)
			}
			if sent.Load() != 1 {
				t.Fatalf("expected one publication, got %d", sent.Load())
			}
		})
	}
}

func TestUnsupportedRichCardKeepsCaptionAndTopic(t *testing.T) {
	for _, long := range []bool{false, true} {
		text := "<b>Result</b>\n"
		if long {
			text += strings.Repeat("Long description\n", 90)
		}
		var count atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if count.Add(1) == 1 {
				if !strings.HasSuffix(r.URL.Path, "/sendRichMessage") {
					t.Error("expected rich card first")
				}
				_, _ = io.WriteString(w, `{"ok":false,"error_code":404,"description":"Not Found"}`)
				return
			}
			if long {
				var msg map[string]any
				if !strings.HasSuffix(r.URL.Path, "/sendMessage") || json.NewDecoder(r.Body).Decode(&msg) != nil || msg["text"] != text || msg["message_thread_id"] != float64(7) {
					t.Error("missing original long text or topic")
				}
			} else if !strings.HasSuffix(r.URL.Path, "/sendPhoto") || r.ParseMultipartForm(8<<20) != nil || r.FormValue("caption") != text || r.FormValue("message_thread_id") != "7" {
				t.Error("missing photo, caption or topic")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":19}}`)
		}))
		h, chats := newTestHandler(t, srv)
		cards := &CardManager{Client: h.Client, Switches: chats, Log: h.Log}
		ctx := withCard(richContext(t.Context(), []any{richParagraph(text)}), cards, common.ChatID{Value: -1}, matchcard.Scene{Kind: "result", Score: "2 : 1"})
		_, err := h.Client.Call(ctx, "sendMessage", map[string]any{"chat_id": int64(-1), "message_thread_id": int64(7), "text": text, "parse_mode": "HTML"})
		srv.Close()
		if err != nil || count.Load() != 2 {
			t.Error("did not recover from unsupported rich method")
		}
	}
}
