package telegram

import (
	"context"
	"errors"
	"strings"
	"testing"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

type testSetupStore struct {
	common.Outbox
	setupSurveyStore
	keys []string
}

func (s *testSetupStore) QueueSetupSurvey(_ context.Context, _ common.ChatID, key, _ string) (bool, error) {
	s.keys = append(s.keys, key)
	return true, nil
}

func TestSetupSurveyAdminConfirmation(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -100})
	s.Active = true
	store := &testSetupStore{}
	h.Outbox = store
	h.RunTx = func(ctx context.Context, f func(context.Context) error) error { return f(ctx) }
	cb := &CallbackQuery{ID: "setup", From: User{ID: 1}, Message: &Message{MessageID: 2, Chat: Chat{ID: s.ChatID.Value, Type: "group"}}}
	run := func(data string) error { _, err := h.routeCallback(t.Context(), cb, s, data); return err }
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleAdministrator})
	if err := run("setup:review:17"); err != nil {
		t.Fatal(err)
	}
	buttons, _ := findKeyboardButtons(*calls)
	var send string
	for _, b := range buttons {
		if strings.HasPrefix(b, "setup:send:") {
			send = b
		}
	}
	if send == "" || len(store.keys) > 0 {
		t.Fatalf("bad preview %v", buttons)
	}
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleMember})
	if err := run(send); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatalf("expected rejection, got %v", err)
	}
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleAdministrator})
	original := s.DefaultTopicID
	changed := int64(6789)
	s.DefaultTopicID = &changed
	if err := run(send); err != nil || len(store.keys) > 0 {
		t.Fatalf("stale confirmation %v %v", store.keys, err)
	}
	s.DefaultTopicID = original
	if err := run(send); err != nil || strings.Join(store.keys, ",") != "1,5" {
		t.Fatalf("selection %v %v", store.keys, err)
	}
}
