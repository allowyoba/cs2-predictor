package telegram

import (
	"context"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// TestHandle_MyChatMemberKickedMarksChatInactive is the regression test for
// the confirmed audit finding: the webhook subscribes to "my_chat_member"
// (see ansible/roles/register_webhook), but until this fix nothing in the
// Update struct or dispatch even parsed it — the bot had no way to learn it
// had been removed from a group and would keep listing that chat as
// manageable/active forever.
func TestHandle_MyChatMemberKickedMarksChatInactive(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	if _, err := chats.Save(context.Background(), chat.Settings{ChatID: chatID, Title: "Our Group", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	update := Update{UpdateID: 1, MyChatMember: &ChatMemberUpdated{
		Chat:          Chat{ID: chatID.Value, Type: "group"},
		NewChatMember: ChatMember{Status: "kicked"},
	}}
	if err := handler.Handle(context.Background(), update); err != nil {
		t.Fatal(err)
	}

	settings, err := chats.Find(context.Background(), chatID)
	if err != nil {
		t.Fatal(err)
	}
	if settings == nil || settings.Active {
		t.Fatalf("expected the chat to be marked inactive after being kicked, got %+v", settings)
	}
}

// TestHandle_MyChatMemberReAddedMarksChatActiveAgain covers the reverse
// transition: the bot is re-added (or re-promoted) after having been
// removed, and the chat becomes manageable again.
func TestHandle_MyChatMemberReAddedMarksChatActiveAgain(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	if _, err := chats.Save(context.Background(), chat.Settings{ChatID: chatID, Title: "Our Group", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: false}); err != nil {
		t.Fatal(err)
	}

	update := Update{UpdateID: 1, MyChatMember: &ChatMemberUpdated{
		Chat:          Chat{ID: chatID.Value, Type: "group"},
		NewChatMember: ChatMember{Status: "member"},
	}}
	if err := handler.Handle(context.Background(), update); err != nil {
		t.Fatal(err)
	}

	settings, err := chats.Find(context.Background(), chatID)
	if err != nil {
		t.Fatal(err)
	}
	if settings == nil || !settings.Active {
		t.Fatalf("expected the chat to be marked active again after being re-added, got %+v", settings)
	}
}

// A my_chat_member update for a chat the bot never exchanged a message in
// (Find returns nil) must be a harmless no-op, not an error.
func TestHandle_MyChatMemberForUnknownChatIsANoOp(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	handler, _ := newTestHandler(t, srv)

	update := Update{UpdateID: 1, MyChatMember: &ChatMemberUpdated{
		Chat:          Chat{ID: -999, Type: "group"},
		NewChatMember: ChatMember{Status: "kicked"},
	}}
	if err := handler.Handle(context.Background(), update); err != nil {
		t.Fatal(err)
	}
}

type membershipObserver struct {
	joined []bool
	titles []string
	ids    []int64
}

func (o *membershipObserver) ChatMembershipChanged(_ context.Context, id int64, title string, joined bool) {
	o.joined = append(o.joined, joined)
	o.titles = append(o.titles, title)
	o.ids = append(o.ids, id)
}

func TestMembershipAlertsTrackPresenceNotPermissions(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	observer := &membershipObserver{}
	h.MembershipObserver = observer
	ctx := context.Background()
	title := "A <group>"
	transitions := []struct {
		old, next ChatMember
		wants     int
	}{
		{ChatMember{Status: "left"}, ChatMember{Status: "member"}, 1},
		{ChatMember{Status: "member"}, ChatMember{Status: "administrator"}, 1},
		{ChatMember{Status: "administrator"}, ChatMember{Status: "restricted", IsMember: true}, 1},
		{ChatMember{Status: "restricted", IsMember: true}, ChatMember{Status: "restricted"}, 2},
		{ChatMember{Status: "restricted"}, ChatMember{Status: "kicked"}, 2},
		{ChatMember{Status: "kicked"}, ChatMember{Status: "member"}, 3},
		{ChatMember{Status: "member"}, ChatMember{Status: "left"}, 4},
	}
	for i, tt := range transitions {
		u := Update{UpdateID: int64(i + 1), MyChatMember: &ChatMemberUpdated{Chat: Chat{ID: -100, Type: "supergroup", Title: &title}, OldChatMember: tt.old, NewChatMember: tt.next}}
		for range 2 {
			if err := h.Handle(ctx, u); err != nil {
				t.Fatal(err)
			}
		}
		if len(observer.joined) != tt.wants {
			t.Fatalf("transition %d: got %v", i, observer.joined)
		}
		saved, err := chats.Find(ctx, common.ChatID{Value: -100})
		if err != nil || saved == nil || saved.Active != chatMemberPresent(tt.next) {
			t.Fatalf("wrong membership state: %+v %v", saved, err)
		}
	}
	for i, joined := range []bool{true, false, true, false} {
		if observer.joined[i] != joined || observer.ids[i] != -100 || observer.titles[i] != title {
			t.Fatalf("wrong alert: %+v", observer)
		}
	}
}

func TestMembershipAlertsIgnorePrivateChatBlocks(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	observer := &membershipObserver{}
	h.MembershipObserver = observer
	if err := h.handleMyChatMember(context.Background(), &ChatMemberUpdated{Chat: Chat{ID: 42, Type: "private"}, OldChatMember: ChatMember{Status: "member"}, NewChatMember: ChatMember{Status: "kicked"}}); err != nil {
		t.Fatal(err)
	}
	if len(observer.joined) != 0 {
		t.Fatal("private block produced a group alert")
	}
}
