package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func TestRichFallbackRespectsChatTextAndEditTarget(t *testing.T) {
	const body = "<b>2:1</b>\n<tg-spoiler>Forecast &amp; analysis</tg-spoiler>"
	for _, tc := range []struct {
		name, media           string
		enabled, edit, noCard bool
	}{
		{name: "disabled"},
		{name: "without card", noCard: true},
		{name: "edit without card", noCard: true, edit: true, media: "rich_photo"},
		{name: "restore plain text", edit: true},
		{name: "disabled after publishing", edit: true, media: "rich_animation"},
		{name: "rejected rich photo", edit: true, enabled: true, media: "rich_photo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
				if n == 1 {
					if tc.edit {
						if method != "editMessageText" {
							t.Error("attempted a new post")
						}
						if tc.enabled {
							if r.ParseMultipartForm(8<<20) != nil || r.FormValue("message_id") != "27" ||
								!strings.Contains(r.FormValue("rich_message"), "attach://card_media") {
								t.Error("wrong rich edit")
							}
						}
						w.WriteHeader(400)
						_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: rich messages are not supported"}`))
					} else {
						if method != "sendRichMessage" {
							t.Error("expected rich text first")
						}
						w.WriteHeader(404)
						_, _ = w.Write([]byte(`{"ok":false,"error_code":404,"description":"Not Found"}`))
					}
					return
				}
				var fields map[string]any
				if n != 2 || json.NewDecoder(r.Body).Decode(&fields) != nil || fields["text"] != body ||
					fields["chat_id"] != float64(-1) || fields["parse_mode"] != "HTML" || fields["reply_markup"] == nil ||
					fields["rich_message"] != nil || fields["card_media"] != nil {
					t.Error("wrong fallback text or buttons")
				}
				if tc.edit {
					if method != "editMessageText" || fields["message_id"] != float64(27) || fields["message_thread_id"] != nil || fields["reply_parameters"] != nil {
						t.Error("wrong fallback target")
					}
				} else if method != "sendMessage" || fields["message_thread_id"] != float64(6) || fields["reply_parameters"] == nil || fields["disable_notification"] != true {
					t.Error("lost topic, reply or silent flag")
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":27,"text":"result"}}`))
			}))
			defer srv.Close()
			h, chats := newTestHandler(t, srv)
			ctx := richContext(common.WithQueuedDelivery(t.Context()), []any{richParagraph(body)})
			if !tc.noCard {
				if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatVisualCards), tc.enabled); err != nil {
					t.Fatal(err)
				}
				ctx = withCard(ctx, &CardManager{Client: h.Client, Switches: chats, Log: h.Log}, common.ChatID{Value: -1}, matchcard.Scene{Kind: "result", First: "A", Second: "B", Score: "2:1"})
			}
			fields := map[string]any{"chat_id": int64(-1), "text": body, "parse_mode": "HTML", "message_thread_id": int64(6), "reply_markup": InlineKeyboard{}, "disable_notification": true, "reply_parameters": map[string]any{"message_id": 11}}
			post := common.PublishedPost{ChatID: -1, TopicID: 6, Media: tc.media}
			if tc.edit {
				post.MessageID = 27
			}
			if err := publishPost(ctx, h.Client, chats, fields, &post); err != nil || calls.Load() != 2 || post.Media != "" || post.MessageID != 27 || fields["text"] != body || fields["rich_message"] != nil {
				t.Fatal("missing or repeated text fallback")
			}
		})
	}
}

func TestRichFallbackOnlyOnExplicitAndSafeRejection(t *testing.T) {
	for _, tc := range []struct {
		name, reason                             string
		code                                     int
		ephemeral, oversize, empty, edit, failed bool
	}{
		{name: "queued backoff", code: 429},
		{name: "temporary failure", code: 500, reason: "method not found"},
		{name: "not an edit error", code: 404, edit: true},
		{name: "permissions", code: 403},
		{name: "other bad request", code: 400, reason: "can't parse entities"},
		{name: "ephemeral", code: 404, ephemeral: true},
		{name: "oversize", code: 404, oversize: true},
		{name: "missing text", code: 404, empty: true},
		{name: "fallback failed", code: 400, reason: "method not found", failed: true},
		{name: "uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if n > 1 {
					if !tc.failed || n > 2 || !strings.HasSuffix(r.URL.Path, "/sendMessage") {
						t.Error("unexpected second request")
					}
					w.WriteHeader(503)
					_, _ = w.Write([]byte(`{"ok":false,"error_code":503,"description":"unavailable"}`))
					return
				}
				if tc.code == 0 {
					_, _ = w.Write([]byte("invalid"))
					return
				}
				w.WriteHeader(tc.code)
				_, _ = fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":%q}`, tc.code, tc.reason)
			}))
			defer srv.Close()
			h, _ := newTestHandler(t, srv)
			ctx := richContext(common.WithQueuedDelivery(t.Context()), []any{richParagraph("Report")})
			payload := map[string]any{"chat_id": int64(-1), "text": "Report"}
			if tc.oversize {
				payload["text"] = strings.Repeat("x", 4097)
			}
			if tc.empty {
				delete(payload, "text")
			}
			if tc.ephemeral {
				ctx = context.WithValue(ctx, presentationKey{}, &presentation{chatID: -1, userID: 22, callbackID: "test"})
			}
			method := "sendMessage"
			if tc.edit {
				method = "editMessageText"
				payload["message_id"] = int64(27)
			}
			_, err := h.Client.Call(ctx, method, payload)
			want := int32(1)
			if tc.failed {
				want++
			}
			if err == nil || calls.Load() != want {
				t.Fatal("unsafe retry or lost error")
			}
		})
	}
}
