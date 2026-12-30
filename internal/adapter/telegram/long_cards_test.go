package telegram

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func TestLongCardPreservesTextAndAttachmentInOneMessage(t *testing.T) {
	const tail = `<a href="https://t.me/example?x=1&amp;y=2">Open</a> <tg-time unix="1800000000" format="dt">18:00</tg-time>`
	list := strings.Repeat("夜空 &amp; Ветер\n", 100)
	body := "<b>Title</b>\n" + list + tail
	for _, tc := range []struct {
		name             string
		chat             int64
		motion, disabled bool
		replies          []string
		want             []string
		failed           bool
	}{
		{name: "default group photo", chat: -1, want: []string{"sendRichMessage"}},
		{name: "animated direct message", chat: 3, motion: true, want: []string{"sendRichMessage"}},
		{name: "animation refused", chat: -1, motion: true, replies: []string{`{"ok":false,"error_code":400,"description":"CHAT_SEND_GIFS_FORBIDDEN"}`}, want: []string{"sendRichMessage", "sendRichMessage"}},
		{name: "photo refused", chat: -1, replies: []string{`{"ok":false,"error_code":400,"description":"CHAT_SEND_PHOTOS_FORBIDDEN"}`}, want: []string{"sendRichMessage", "sendMessage"}},
		{name: "unsupported", chat: -1, replies: []string{`{"ok":false,"error_code":404,"description":"Not Found"}`}, want: []string{"sendRichMessage", "sendMessage"}},
		{name: "uncertain", chat: -1, replies: []string{`invalid`}, want: []string{"sendRichMessage"}, failed: true},
		{name: "server failure", chat: -1, replies: []string{`{"ok":false,"error_code":500,"description":"method not found"}`}, want: []string{"sendRichMessage"}, failed: true},
		{name: "disabled", chat: -1, disabled: true, want: []string{"sendMessage"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var methods []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := len(methods)
				method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				methods = append(methods, method)
				switch method {
				case "sendRichMessage":
					verifyLongCard(t, r, tc.motion && i == 0)
				case "sendMessage":
					var msg map[string]any
					if err := json.NewDecoder(r.Body).Decode(&msg); err != nil || msg["text"] != body || msg["message_thread_id"] != float64(7) || msg["reply_markup"] == nil || msg["rich_message"] != nil {
						t.Error("incomplete text fallback")
					}
				default:
					t.Errorf("wrong method %s", method)
				}
				if i < len(tc.replies) {
					_, _ = io.WriteString(w, tc.replies[i])
					return
				}
				_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":7}}`)
			}))
			defer srv.Close()
			h, chats := newTestHandler(t, srv)
			source := common.ChatID{Value: -1}
			if tc.motion {
				_ = chats.SetNotifyEnabled(t.Context(), common.ScopeChat, source.Value, string(common.ChatWidgetMotion), true)
			}
			if tc.disabled {
				_ = chats.SetNotifyEnabled(t.Context(), common.ScopeChat, source.Value, string(common.ChatVisualCards), false)
			}
			manager := &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}
			ctx := withCard(t.Context(), manager, source, matchcard.Scene{Kind: "finalists", Entries: []matchcard.Entry{{Name: "Example", Rank: 1}}})
			payload := map[string]any{"chat_id": tc.chat, "text": body, "parse_mode": "HTML", "message_thread_id": int64(7), "reply_markup": InlineKeyboard{InlineKeyboard: [][]InlineButton{{button("Open", "open")}}}, "reply_parameters": map[string]any{"message_id": 3}, "disable_notification": true}
			if _, err := h.Client.Call(ctx, "sendMessage", payload); (err != nil) != tc.failed || !slices.Equal(methods, tc.want) {
				t.Fatalf("methods=%v failed=%t", methods, err != nil)
			}
		})
	}
}

func verifyLongCard(t *testing.T, r *http.Request, animated bool) {
	t.Helper()
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		t.Error(err)
		return
	}
	if r.FormValue("message_thread_id") != "7" || r.FormValue("reply_markup") == "" || r.FormValue("disable_notification") != "true" || r.FormValue("reply_parameters") == "" || r.FormValue("caption") != "" {
		t.Error("lost message context")
	}
	file, _, err := r.FormFile("card_media")
	if err != nil {
		t.Error(err)
		return
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	kind, magic := "photo", "\x89PNG"
	if animated {
		kind, magic = "animation", "GIF89a"
	}
	if err != nil || !bytes.HasPrefix(data, []byte(magic)) {
		t.Error("wrong attachment format")
	}
	var rich struct {
		Blocks []any `json:"blocks"`
	}
	if err := json.Unmarshal([]byte(r.FormValue("rich_message")), &rich); err != nil || len(rich.Blocks) != 2 {
		t.Error("invalid rich blocks")
		return
	}
	media := rich.Blocks[0].(map[string]any)
	if media["type"] != kind || media[kind].(map[string]any)["media"] != "attach://card_media" {
		t.Error("lost media reference")
	}
	text := recordedRich(rich.Blocks[1])
	if text != "<b>Title</b>\n"+strings.Repeat("夜空 & Ветер\n", 100)+"Open 18:00\n" {
		t.Error("list changed")
	}
	parts := rich.Blocks[1].(map[string]any)["text"].([]any)
	link := parts[len(parts)-3].(map[string]any)
	timestamp := parts[len(parts)-1].(map[string]any)
	if link["type"] != "url" || link["url"] != "https://t.me/example?x=1&y=2" || timestamp["type"] != "date_time" || timestamp["unix_time"] != float64(1800000000) || timestamp["date_time_format"] != "dt" {
		t.Error("lost link or timestamp")
	}
}
