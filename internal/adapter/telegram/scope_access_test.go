package telegram

import (
	"errors"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func TestGroupLinkDoesNotFollowAnotherSession(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	user := common.UserID{Value: 42}
	a, b := common.ChatID{Value: -10}, common.ChatID{Value: -20}
	ctx := withCallbackScope(t.Context(), chatScope(a))
	chats.settings[b.Value] = chat.Settings{ChatID: b, Active: true}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	if err := chats.SetDMSession(ctx, user, b); err != nil {
		t.Fatal(err)
	}
	denied := func() {
		t.Helper()
		if _, ok, _ := h.targetManagedChat(ctx, user); ok {
			t.Fatal("unreadable group fell through to another chat")
		}
		if stored, _ := chats.DMSession(ctx, user); stored == nil || *stored != b {
			t.Fatal("stale callback changed DM session")
		}
	}
	denied()
	chats.settings[a.Value] = chat.Settings{ChatID: a, Active: false}
	denied()
	chats.settings[a.Value] = chat.Settings{ChatID: a, Active: true}
	for _, check := range []fakeMembership{{role: chat.RoleKicked}, {role: chat.RoleLeft}, {err: errors.New("offline")}} {
		h.Authorization = chat.NewAuthorizationService(chats, check)
		denied()
		if settings, _ := h.readableGroup(ctx, a, user); settings != nil {
			t.Fatal("stale deep link accepted")
		}
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	if s, ok, err := h.targetManagedChat(ctx, user); err != nil || !ok || s.ChatID != a {
		t.Fatal("valid group link rejected")
	}
}
