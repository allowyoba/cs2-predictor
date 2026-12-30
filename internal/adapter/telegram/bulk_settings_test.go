package telegram

import (
	"context"
	"slices"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// perChatMembership grants administrator rights only in the chats named,
// so a manager who has since been demoted in one of their chats can be
// modelled — the case a bulk write has to survive.
type perChatMembership struct {
	admins map[int64][]common.UserID
}

func (m perChatMembership) Role(_ context.Context, chatID common.ChatID, userID common.UserID) (chat.MemberRole, error) {
	if slices.Contains(m.admins[chatID.Value], userID) {
		return chat.RoleAdministrator, nil
	}
	return chat.RoleMember, nil
}

func (m perChatMembership) Administrators(_ context.Context, chatID common.ChatID) ([]common.UserID, error) {
	return m.admins[chatID.Value], nil
}

// setupBulkTest builds a manager with three chats: the source they are
// looking at, another they still manage, and one they were demoted in.
func setupBulkTest(t *testing.T) (*UpdateHandler, *fakeChats, chat.Settings, *[]map[string]any) {
	t.Helper()
	server, calls := newRecordingServer(t)
	t.Cleanup(server.Close)
	handler, chats := newTestHandler(t, server)
	admin := common.UserID{Value: 1}

	source := chat.Settings{ChatID: common.ChatID{Value: -1}, Title: "Source", Locale: common.LocaleRU, Timezone: "Europe/Moscow", Active: true}
	other := chat.Settings{ChatID: common.ChatID{Value: -2}, Title: "Other", Locale: common.LocaleEN, Timezone: "UTC", Active: true}
	demoted := chat.Settings{ChatID: common.ChatID{Value: -3}, Title: "Demoted", Locale: common.LocaleEN, Timezone: "UTC", Active: true}
	ctx := context.Background()
	for _, s := range []chat.Settings{source, other, demoted} {
		if _, err := chats.Save(ctx, s); err != nil {
			t.Fatal(err)
		}
		_ = chats.RecordManaged(ctx, s.ChatID, admin)
	}

	handler.Authorization = chat.NewAuthorizationService(chats, perChatMembership{admins: map[int64][]common.UserID{
		source.ChatID.Value: {admin},
		other.ChatID.Value:  {admin},
		// none for the demoted chat: they are only in the managed index
		// because they used to have rights there.
	}})
	handler.AdminActions = &fakeAdminActions{}
	return handler, chats, source, calls
}

func bulkCallback(data string, private bool) *CallbackQuery {
	chatType, chatID := "supergroup", int64(-1)
	if private {
		chatType, chatID = "private", int64(1)
	}
	return &CallbackQuery{ID: "cb", From: User{ID: 1, FirstName: "Admin"},
		Message: &Message{MessageID: 5, Chat: Chat{ID: chatID, Type: chatType}}, Data: &data}
}

// Copying settings between chats is a DM-panel idea: in a group it would
// reach into chats nobody in that room can see.
func TestSettingsView_OffersBulkApplyOnlyInDM(t *testing.T) {
	handler, _, source, calls := setupBulkTest(t)

	for _, private := range []bool{false, true} {
		*calls = nil
		data := "cfg:section:results"
		if _, err := handler.routeCallback(context.Background(), bulkCallback(data, private), source, data); err != nil {
			t.Fatal(err)
		}
		cds, _ := findKeyboardButtons(*calls)
		if got := slices.Contains(cds, "copy:menu"); got != private {
			t.Fatalf("private=%v: bulk button present = %v, want %v (buttons: %v)", private, got, private, cds)
		}
	}
}

func TestBulkApply_WritesEveryManagedChatButTheSource(t *testing.T) {
	handler, chats, source, calls := setupBulkTest(t)

	data := reviewBulkTimezone(t, handler, source, calls)
	if _, err := handler.routeCallback(context.Background(), bulkCallback(data, true), source, data); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	other, _ := chats.Find(ctx, common.ChatID{Value: -2})
	if other.Timezone != source.Timezone {
		t.Fatalf("other chat timezone = %q, want the source's %q", other.Timezone, source.Timezone)
	}
	// Only the named setting travels: the other chat keeps its own language.
	if other.Locale != common.LocaleEN {
		t.Fatalf("other chat locale = %q, want it untouched (en)", other.Locale)
	}
	// The chat they were demoted in must be left alone.
	demoted, _ := chats.Find(ctx, common.ChatID{Value: -3})
	if demoted.Timezone != "UTC" {
		t.Fatalf("a chat the user no longer manages was written to (timezone = %q)", demoted.Timezone)
	}
}

func TestBulkApply_ReportsOnlyReviewedGroups(t *testing.T) {
	handler, _, source, calls := setupBulkTest(t)

	data := reviewBulkTimezone(t, handler, source, calls)
	if _, err := handler.routeCallback(context.Background(), bulkCallback(data, true), source, data); err != nil {
		t.Fatal(err)
	}

	text := lastText(*calls)
	if !strings.Contains(text, handler.Texts.Get("bulk.applied", common.LocaleRU, bold(handler.Texts.Get(historyKindKey("timezone"), common.LocaleRU)), 1)) {
		t.Fatalf("expected a report of 1 applied chat, got %q", text)
	}
	if strings.Contains(text, handler.Texts.Get("bulk.skipped", common.LocaleRU, 1)) {
		t.Fatalf("unreviewed chat counted as a target, got %q", text)
	}
}

// A bulk write is the one action here whose blast radius is larger than
// one chat, so it must name the chats it will touch before touching them.
func TestBulkConfirm_NamesTheTargetChatsBeforeApplying(t *testing.T) {
	handler, chats, source, calls := setupBulkTest(t)

	data := "copy:ask:locale"
	if _, err := handler.routeCallback(context.Background(), bulkCallback(data, true), source, data); err != nil {
		t.Fatal(err)
	}

	text := lastText(*calls)
	if !strings.Contains(text, "Other") || strings.Contains(text, "Demoted") {
		t.Fatalf("confirmation screen must list the target chats, got %q", text)
	}
	cds, _ := findKeyboardButtons(*calls)
	if !containsPrefix(cds, "copy:do:locale:") {
		t.Fatalf("expected an apply button, got %v", cds)
	}
	// Nothing may have been written yet.
	other, _ := chats.Find(context.Background(), common.ChatID{Value: -2})
	if other.Locale != common.LocaleEN {
		t.Fatal("the confirmation screen wrote the setting before it was confirmed")
	}
}

func TestBulkApply_RecordsEachChangeInTheTargetChatsOwnHistory(t *testing.T) {
	handler, _, source, calls := setupBulkTest(t)
	log := handler.AdminActions.(*fakeAdminActions)

	data := reviewBulkTimezone(t, handler, source, calls)
	if _, err := handler.routeCallback(context.Background(), bulkCallback(data, true), source, data); err != nil {
		t.Fatal(err)
	}

	if len(log.recorded) != 1 {
		t.Fatalf("recorded %d history entries, want 1 (one per chat actually changed)", len(log.recorded))
	}
	got := log.recorded[0]
	if got.ChatID.Value != -2 || got.Kind != "timezone" || got.Detail != source.Timezone {
		t.Fatalf("history entry = %+v, want the target chat's own timezone change", got)
	}
}

func reviewBulkTimezone(t *testing.T, h *UpdateHandler, source chat.Settings, calls *[]map[string]any) string {
	const kind = "timezone"
	t.Helper()
	data := "copy:ask:" + kind
	if _, err := h.routeCallback(t.Context(), bulkCallback(data, true), source, data); err != nil {
		t.Fatal(err)
	}
	cds, _ := findKeyboardButtons(*calls)
	*calls = nil
	for _, cb := range cds {
		if strings.HasPrefix(cb, "copy:do:"+kind+":") {
			if len(chatScope(source.ChatID).prefix()+cb) > callbackDataLimit {
				t.Fatal("cannot scope confirmation to source group")
			}
			return cb
		}
	}
	t.Fatal("missing confirmation")
	return ""
}

func TestBulkSettingsNeverListsOtherChatsInGroup(t *testing.T) {
	h, chats, source, calls := setupBulkTest(t)
	confirm := reviewBulkTimezone(t, h, source, calls)
	for _, data := range []string{"copy:menu", "copy:ask:timezone", confirm} {
		*calls = nil
		if err := h.handleCallback(t.Context(), bulkCallback(data, false)); err != nil {
			t.Fatal(err)
		}
		privateCallbackAlert(t, *calls)
	}
	if chats.settings[-2].Timezone != "UTC" {
		t.Fatal("copied from a group")
	}
}

func TestBulkNeedsFreshReviewAfterChange(t *testing.T) {
	for _, tc := range []string{"source", "new", "revoked", "inactive", "legacy", "different actor", "title"} {
		t.Run(tc, func(t *testing.T) {
			h, chats, source, calls := setupBulkTest(t)
			data := reviewBulkTimezone(t, h, source, calls)
			actor := common.UserID{Value: 1}
			roles := perChatMembership{admins: map[int64][]common.UserID{-1: {actor}, -2: {actor}}}
			switch tc {
			case "source":
				source.Timezone = "Europe/London"
			case "new":
				roles.admins[-3] = []common.UserID{actor}
			case "revoked":
				delete(roles.admins, -2)
				chats.moderators[[2]int64{-2, 1}] = true
				chats.permissions[[2]int64{-2, 1}] = chat.PresetStatsOnly()
			case "inactive":
				other := chats.settings[-2]
				other.Active = false
				chats.settings[-2] = other
			case "legacy":
				data = "copy:do:timezone"
			case "different actor":
				actor.Value = 2
				roles.admins = map[int64][]common.UserID{-1: {actor}, -2: {actor}}
				chats.managed[[2]int64{-2, 2}] = true
			case "title":
				other := chats.settings[-2]
				other.Title = "Renamed"
				chats.settings[-2] = other
			}
			h.Authorization = chat.NewAuthorizationService(chats, roles)
			cb := bulkCallback(data, true)
			cb.From.ID = actor.Value
			cb.Message.Chat.ID = actor.Value
			ctx, n := common.ObserveNavigation(t.Context())
			if _, err := h.routeCallback(ctx, cb, source, data); err != nil {
				t.Fatal(err)
			}
			if n.Result() != "invalid" || !strings.Contains(lastText(*calls), ru(t, "bulk.changed")) {
				t.Fatal("missing review notice")
			}
			if chats.settings[-2].Timezone != "UTC" || chats.settings[-3].Timezone != "UTC" || len(h.AdminActions.(*fakeAdminActions).recorded) != 0 {
				t.Fatal("wrote an unreviewed setting")
			}
			if tc == "revoked" && strings.Contains(lastText(*calls), "Other") {
				t.Fatal("included revoked target")
			}
		})
	}
}
