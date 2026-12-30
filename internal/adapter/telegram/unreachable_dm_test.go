package telegram

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMiniAppAccessBlockedBotIsDiscardedWithoutRetry(t *testing.T) {
	for _, decision := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(403)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`))
		}))
		defer server.Close()
		h, chats := newTestHandler(t, server)
		chats.reachable[101] = true
		p := NewMiniAppAccessPublisher(h.Client, chats, h.Texts, nil)
		b, _ := json.Marshal(common.MiniAppAccessNotification{ChatID: 101, UserID: 42, Decision: decision})
		err := p.Publish(context.Background(), common.OutboxMessage{Payload: string(b)})
		var discarded *common.DiscardedError
		if !errors.As(err, &discarded) {
			t.Fatalf("must discard, got %v", err)
		}
		if chats.reachable[101] {
			t.Fatal("blocked user remained reachable")
		}
	}
}
