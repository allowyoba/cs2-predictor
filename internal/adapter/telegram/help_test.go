package telegram

import (
	"context"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func TestHelpCommand_GroupRendersReferenceInLocale(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})

	text := "/help"
	msg := &Message{Chat: Chat{ID: -1, Type: "group"}, From: &User{ID: 1}, Text: &text}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	body := findSendMessageText(t, *calls)
	// A group is shown the commands that work in a group; the private-chat
	// half of the old combined page was always about somewhere else.
	if !strings.Contains(body, ru(t, "help.group")) {
		t.Fatalf("expected the RU group help text, got %q", body)
	}
}

func TestHelpCommand_PrivateWorksWithNoActiveSession(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, _ := newTestHandler(t, srv) // no chat/session set up at all

	text := "/help"
	msg := &Message{Chat: Chat{ID: 42, Type: "private"}, From: &User{ID: 1}, Text: &text}
	if err := handler.handlePrivateMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	body := findSendMessageText(t, *calls)
	if !strings.Contains(body, ru(t, "help.private")) {
		t.Fatalf("expected the RU private help text, got %q", body)
	}
}

func TestMenuHelpCallback_RendersAndBacksToMainMenu(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})

	data := "g:help"
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Any"}, Message: &Message{MessageID: 1, Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), cb); err != nil {
		t.Fatal(err)
	}
	var edited map[string]any
	for _, c := range *calls {
		if c["__method"] == "editMessageText" {
			edited = c
		}
	}
	if edited == nil {
		t.Fatal("expected an editMessageText call for g:help")
	}
	text := recordedText(edited)
	if !strings.Contains(text, ru(t, "help.group")) {
		t.Fatalf("expected the group help text, got %q", text)
	}
	kb, _ := edited["reply_markup"].(map[string]any)
	rows, _ := kb["inline_keyboard"].([]any)
	// Two rows: the rules shortcut — the question people ask right after
	// "what are the commands" — and the back button beneath it.
	if len(rows) != 2 {
		t.Fatalf("expected a rules row and a back row, got %+v", rows)
	}
	row, _ := rows[len(rows)-1].([]any)
	btn, _ := row[0].(map[string]any)
	if btn["callback_data"] != "g:home" {
		t.Fatalf("expected the back button to point at g:home, got %+v", btn)
	}
}

func TestPstatsHelpCallback_RendersAndBacksToSettings(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, _ := newTestHandler(t, srv)

	data := "me:help"
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Any"}, Message: &Message{MessageID: 1, Chat: Chat{ID: 1, Type: "private"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), cb); err != nil {
		t.Fatal(err)
	}
	var edited map[string]any
	for _, c := range *calls {
		if c["__method"] == "editMessageText" {
			edited = c
		}
	}
	if edited == nil {
		t.Fatal("expected an editMessageText call for me:help")
	}
	// The back button is the last row on every screen; the rules shortcut
	// sits above it.
	kb, _ := edited["reply_markup"].(map[string]any)
	rows, _ := kb["inline_keyboard"].([]any)
	lastRow, _ := rows[len(rows)-1].([]any)
	btn, _ := lastRow[0].(map[string]any)
	if btn["callback_data"] != "d:settings" {
		t.Fatalf("expected the back button to point at settings, got %+v", btn)
	}
}

func TestPstatsHelpCallback_ManagerBacksToSettings(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	if _, err := chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := chats.RecordManaged(context.Background(), chatID, common.UserID{Value: 1}); err != nil {
		t.Fatal(err)
	}

	data := "me:help"
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Any"}, Message: &Message{MessageID: 1, Chat: Chat{ID: 1, Type: "private"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), cb); err != nil {
		t.Fatal(err)
	}
	var edited map[string]any
	for _, c := range *calls {
		if c["__method"] == "editMessageText" {
			edited = c
		}
	}
	if edited == nil {
		t.Fatal("expected an editMessageText call for me:help")
	}
	kb, _ := edited["reply_markup"].(map[string]any)
	rows, _ := kb["inline_keyboard"].([]any)
	lastRow, _ := rows[len(rows)-1].([]any)
	btn, _ := lastRow[0].(map[string]any)
	if btn["callback_data"] != "d:settings" {
		t.Fatalf("expected the back button to point at settings, got %+v", btn)
	}
}

func TestPrivateRulesDoNotDependOnManagedGroup(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	for _, origin := range []string{"home", "settings"} {
		data := "me:rules:" + origin
		*calls = nil
		if err := h.handleCallback(t.Context(), dmCallback(data)); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		want := ternary(origin == "home", "me:help:home", "me:help")
		if len(buttons) != 1 || buttons[0] != want {
			t.Fatalf("unexpected return %v", buttons)
		}
		*calls = nil
		if err := h.handleCallback(t.Context(), dmCallback(want)); err != nil {
			t.Fatal(err)
		}
		buttons, _ = findKeyboardButtons(*calls)
		if !containsPrefix(buttons, data) || !containsPrefix(buttons, "d:"+origin) {
			t.Fatal("lost help origin")
		}
	}
}
