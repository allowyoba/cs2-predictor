package telegram

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func TestRestrictedMembershipRequiresCurrentPresence(t *testing.T) {
	for _, present := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"status":"restricted","is_member":%t}}`, present)
		}))
		client := NewClient(Config{BaseURL: server.URL, Token: "test"}, server.Client())
		role, err := NewMembershipAdapter(client).Role(context.Background(), common.ChatID{Value: -1}, common.UserID{Value: 42})
		server.Close()
		want := chat.RoleLeft
		if present {
			want = chat.RoleRestricted
		}
		if err != nil || role != want {
			t.Fatalf("present=%v role=%v err=%v", present, role, err)
		}
	}
}
