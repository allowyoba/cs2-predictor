package telegram

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func TestCloseMenuAfterDeleteWindow(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		textStatus, keyboardStatus int
		textErr, keyboardErr       string
		retry, deferDelivery       bool
	}{
		{name: "media", textStatus: 400, keyboardStatus: 200},
		{name: "keyboard already gone", textStatus: 400, keyboardStatus: 400, keyboardErr: "message is not modified"},
		{name: "removed during cleanup", textStatus: 400, keyboardStatus: 400, keyboardErr: "message to edit not found"},
		{name: "rate limited keyboard", textStatus: 400, keyboardStatus: 429, retry: true, deferDelivery: true},
		{name: "ambiguous keyboard", textStatus: 400, keyboardStatus: 502, retry: true},
		{name: "message deleted", textStatus: 400, textErr: "message to edit not found"},
		{name: "bot removed", textStatus: 403},
		{name: "rate limited text", textStatus: 429, retry: true, deferDelivery: true},
		{name: "ambiguous text", textStatus: 503, retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
				calls = append(calls, method)
				var fields map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&fields) != nil || string(fields["chat_id"]) != "-5" || string(fields["message_id"]) != "42" || string(fields["reply_markup"]) != `{"inline_keyboard":[]}` {
					t.Error("wrong cleanup target or keyboard")
				}
				status, reason := tc.textStatus, tc.textErr
				switch method {
				case "editMessageText":
					if fields["text"] == nil {
						t.Error("missing expiry notice")
					}
				case "editMessageReplyMarkup":
					if len(fields) != 3 {
						t.Error("keyboard cleanup changed the card")
					}
					status, reason = tc.keyboardStatus, tc.keyboardErr
				default:
					t.Error("unexpected Telegram method")
				}
				if status == 200 {
					_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
					return
				}
				if status == 0 {
					status = 500
				}
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":%q,"parameters":{"retry_after":5}}`, status, reason)
			}))
			defer server.Close()
			h, _ := newTestHandler(t, server)
			store := &menuTestStore{}
			cleanup := &MenuCleanup{Store: store, Client: h.Client, Texts: h.Texts, Clock: h.Clock}
			m := chat.MenuMessage{ChatID: common.ChatID{Value: -5}, MessageID: 42, Locale: common.LocaleEN, CreatedAt: h.Clock.Now().Add(-48*time.Hour - time.Minute)}
			err := cleanup.close(common.WithQueuedDelivery(t.Context()), m)
			var deferred *common.DeferredError
			wantForgotten := 1
			if tc.retry {
				wantForgotten = 0
			}
			if (err != nil) != tc.retry || errors.As(err, &deferred) != tc.deferDelivery || len(store.forgotten) != wantForgotten {
				t.Error("incorrect retry or removal decision")
			}
			want := "editMessageText"
			if tc.keyboardStatus != 0 {
				want += ",editMessageReplyMarkup"
			}
			if strings.Join(calls, ",") != want {
				t.Errorf("unexpected calls %v", calls)
			}
		})
	}
}
