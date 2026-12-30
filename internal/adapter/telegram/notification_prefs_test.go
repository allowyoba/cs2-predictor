package telegram

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func notifyCallback(data string) *CallbackQuery {
	return &CallbackQuery{ID: "cb", From: User{ID: 42, FirstName: "Alex"},
		Message: &Message{MessageID: 3, Chat: Chat{ID: 42, Type: "private"}}, Data: &data}
}

// Nothing may be enabled until the person turns it on themselves: an
// unsolicited private message from a bot is spam.
func TestNotifications_DefaultToOff(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)

	if err := handler.handlePrivateCallback(context.Background(), notifyCallback("prefs:home")); err != nil {
		t.Fatal(err)
	}

	prefs, err := chats.NotifySettings(context.Background(), common.ScopeUser, 42)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range common.PersonalNotificationKinds {
		if prefs[string(kind)] {
			t.Fatalf("%s is on, want everything off until asked for", kind)
		}
	}
	label := allButtonLabels(*calls)["prefs:set:on:"+string(common.NotifyResultRecaps)]
	if !strings.HasPrefix(label, "○ ") {
		t.Fatalf("recaps switch does not read as off: %q", label)
	}
}

func TestNotifications_ToggleTurnsOneKindOnAndBackOff(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	ctx := context.Background()
	userID := common.UserID{Value: 42}

	for range 2 {
		if err := handler.handlePrivateCallback(ctx, notifyCallback("prefs:set:on:"+string(common.NotifyResultRecaps))); err != nil {
			t.Fatal(err)
		}
	}
	prefs, _ := chats.NotifySettings(ctx, common.ScopeUser, userID.Value)
	if !prefs[string(common.NotifyResultRecaps)] {
		t.Fatal("the recaps opt-in did not take effect")
	}
	if prefs[string(common.NotifyPollReminders)] {
		t.Fatal("toggling one kind switched on the other as well")
	}

	// The same button turns it back off — a person who regrets it must not
	// have to go looking for where.
	if err := handler.handlePrivateCallback(ctx, notifyCallback("prefs:set:off:"+string(common.NotifyResultRecaps))); err != nil {
		t.Fatal(err)
	}
	prefs, _ = chats.NotifySettings(ctx, common.ScopeUser, userID.Value)
	if prefs[string(common.NotifyResultRecaps)] {
		t.Fatal("the opt-in could not be reversed")
	}
}

// An unknown notification kind is a validationError internally, but by the
// time it reaches the caller it must already be handled — the same
// handleCommandError treatment every callback error gets — not leaked out
// raw: the person just gets a generic "couldn't complete that" reply.
func TestNotifications_UnknownKindIsRejected(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)

	err := handler.handlePrivateCallback(context.Background(), notifyCallback("prefs:set:on:everything"))
	if err != nil {
		t.Fatalf("err = %v, want nil — a validationError must already be handled by handleCommandError", err)
	}
	if !strings.Contains(lastText(*calls), ru(t, "error.generic")) {
		t.Fatalf("expected the generic error reply, got %q", lastText(*calls))
	}
}

func TestPrivateStatsMenu_OffersNotifications(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)

	if err := handler.handlePrivateCallback(context.Background(), notifyCallback("d:home")); err != nil {
		t.Fatal(err)
	}
	cds, _ := findKeyboardButtons(*calls)
	if !slices.Contains(cds, "d:settings") {
		t.Fatalf("expected a settings button in the DM menu, got %v", cds)
	}

	if err := handler.handlePrivateCallback(context.Background(), notifyCallback("d:settings")); err != nil {
		t.Fatal(err)
	}
	cds, _ = findKeyboardButtons(*calls)
	if !slices.Contains(cds, "prefs:home") {
		t.Fatalf("expected a notifications button in the settings menu, got %v", cds)
	}
}

// The chat's own switchboard: the same rule as the DM one, for the room
// rather than for a person.
func TestChatNotifications_DefaultsAndToggleIndependently(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	ctx := context.Background()
	chatID := common.ChatID{Value: -4242}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	if err := handler.chatNotificationsMenu(ctx, replyTarget{chatID: common.ChatID{Value: 42}}, chatID, common.LocaleRU); err != nil {
		t.Fatal(err)
	}
	for _, category := range common.ChatPreferenceCategories {
		if err := handler.chatPreferenceCategoryMenu(ctx, replyTarget{chatID: common.ChatID{Value: 42}}, chatID, common.LocaleRU, category); err != nil {
			t.Fatal(err)
		}
	}
	cds, _ := findKeyboardButtons(*calls)
	for _, kind := range common.ChatNotificationKinds {
		if !slices.Contains(cds, preferenceAction("cfg:pref:", string(kind), common.ChatNotificationEnabled(nil, kind))) {
			t.Fatalf("no switch for %s, so it could never be turned off: %v", kind, cds)
		}
	}
	for _, kind := range common.ChatNotificationKinds {
		label := allButtonLabels(*calls)[preferenceAction("cfg:pref:", string(kind), common.ChatNotificationEnabled(nil, kind))]
		prefix := "○ "
		if kind == common.ChatPlayerYear || kind == common.ChatPollMedia || kind == common.ChatVisualCards {
			prefix = "✓ "
		}
		if !strings.HasPrefix(label, prefix) {
			t.Fatalf("%s unexpected default: %q", kind, label)
		}
	}

	if err := handler.setChatNotification(ctx, &CallbackQuery{}, chatID, common.ChatNotifyDigests, true); err != nil {
		t.Fatal(err)
	}
	prefs, _ := chats.NotifySettings(ctx, common.ScopeChat, chatID.Value)
	if !prefs[string(common.ChatNotifyDigests)] {
		t.Fatal("the digest switch did not take effect")
	}
	for _, kind := range common.ChatNotificationKinds {
		if kind != common.ChatNotifyDigests && prefs[string(kind)] {
			t.Fatalf("turning digests on also turned %s on", kind)
		}
	}

	if err := handler.chatPreferenceCategoryMenu(ctx, sendTarget(chatID, nil), chatID, common.LocaleRU, "standings"); err != nil {
		t.Fatal(err)
	}
	// The toggled switch's own button must now read as on, and every other
	// switch must still read as off — the state has to be visible per
	// button, not just true in the database.
	afterToggle := allButtonLabels([]map[string]any{(*calls)[len(*calls)-1]})
	for _, kind := range common.ChatNotificationKinds {
		if common.PreferenceCategory(common.ScopeChat, string(kind)) != "standings" {
			continue
		}
		label := afterToggle[preferenceAction("cfg:pref:", string(kind), common.ChatNotificationEnabled(prefs, kind))]
		if kind == common.ChatNotifyDigests || kind == common.ChatPlayerYear {
			if !strings.HasPrefix(label, "✓ ") {
				t.Fatalf("digests switch does not read as on: %q", label)
			}
			continue
		}
		if !strings.HasPrefix(label, "○ ") {
			t.Fatalf("%s switch does not read as off: %q", kind, label)
		}
	}
}

// Every operator alert must be reachable from the alerts screen, or it is
// an alert nobody can silence.
func TestOperatorAlerts_EveryKindHasASwitchAndExpectedDefault(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)

	if err := handler.alertsMenu(context.Background(), replyTarget{chatID: common.ChatID{Value: 42}}, common.ChatID{Value: 42}, common.LocaleRU); err != nil {
		t.Fatal(err)
	}
	cds, _ := findKeyboardButtons(*calls)
	for _, kind := range common.AdminAlertKinds {
		if !slices.Contains(cds, preferenceAction("ops:alert:", string(kind), common.OperatorAlertEnabled(nil, kind))) {
			t.Fatalf("no switch for the %s alert: %v", kind, cds)
		}
	}
	for _, kind := range common.AdminAlertKinds {
		label := allButtonLabels(*calls)[preferenceAction("ops:alert:", string(kind), common.OperatorAlertEnabled(nil, kind))]
		prefix := "○ "
		if kind == common.AdminAlertChatMembership {
			prefix = "✓ "
		}
		if !strings.HasPrefix(label, prefix) {
			t.Fatalf("wrong default for %s: %q", kind, label)
		}
	}
}

// Through the real callback route, not the screen function: an exact route
// is handed the whole string it matched, so a handler that treats the
// remainder as a notification kind reads "cfg:notify" as one and
// answers the group with "could not do that". The direct-call test above
// could never have caught it.
func TestChatNotifications_OpenAndToggleFromPrivateGroupSettings(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	ctx := context.Background()
	chatID := common.ChatID{Value: -100}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	tap := func(data string) {
		t.Helper()
		data = chatScope(chatID).prefix() + data
		cb := &CallbackQuery{ID: "cb", From: User{ID: 7, FirstName: "Admin"},
			Message: &Message{MessageID: 1, Chat: Chat{ID: 7, Type: "private"}}, Data: &data}
		if err := handler.handleCallback(ctx, cb); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(lastText(*calls), ru(t, "error.generic")) {
			t.Fatalf("%q answered with the generic failure", data)
		}
	}

	tap("cfg:notify")
	tap("cfg:notifycat:standings")
	cds, _ := findKeyboardButtons(*calls)
	if !slices.Contains(cds, "cfg:pref:on:"+string(common.ChatNotifyDigests)) {
		t.Fatalf("the notifications screen did not render its switches: %v", cds)
	}

	for range 2 {
		tap("cfg:pref:on:" + string(common.ChatNotifyDigests))
	}
	prefs, _ := chats.NotifySettings(ctx, common.ScopeChat, chatID.Value)
	if !prefs[string(common.ChatNotifyDigests)] {
		t.Fatal("tapping the switch through the route did not store anything")
	}
}

// The scoring rules belong on the screen that shows the scores, and
// nowhere twice. Somebody looking at a points table and wondering how the
// points were arrived at should not have to go up a menu to a command
// reference to find out.
func TestRules_LiveOnTheBoardThatShowsThePoints(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	ctx := context.Background()
	chatID := common.ChatID{Value: -100}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	data := "rank:p:a:0"
	cb := &CallbackQuery{ID: "cb", From: User{ID: 7, FirstName: "Admin"},
		Message: &Message{MessageID: 1, Chat: Chat{ID: chatID.Value, Type: "group"}}, Data: &data}
	if err := handler.handleCallback(ctx, cb); err != nil {
		t.Fatal(err)
	}
	cds, _ := findKeyboardButtons(*calls)
	var rules int
	for _, cd := range cds {
		if cd == "rank:q:a:0" {
			rules++
		}
	}
	if rules != 1 {
		t.Fatalf("the leaderboard offers the rules %d times, want exactly one: %v", rules, cds)
	}
	*calls = nil
	data = "rank:q:a:0"
	if err := handler.handleCallback(ctx, cb); err != nil {
		t.Fatal(err)
	}
	cds, _ = findKeyboardButtons(*calls)
	if !slices.Contains(cds, "rank:p:a:0") {
		t.Fatalf("rules must return to the original leaderboard: %v", cds)
	}

}

func TestMembershipAlertTogglePersistsExplicitOptOut(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	ctx := context.Background()
	id := common.ChatID{Value: 42}
	for _, expected := range []bool{false, false, true, true} {
		if err := h.setAlert(ctx, sendTarget(id, nil), id, common.LocaleEN, ternary(expected, "on:", "off:")+string(common.AdminAlertChatMembership)); err != nil {
			t.Fatal(err)
		}
		prefs, err := chats.NotifySettings(ctx, common.ScopeOperator, id.Value)
		if err != nil {
			t.Fatal(err)
		}
		if on, exists := prefs[string(common.AdminAlertChatMembership)]; !exists || on != expected {
			t.Fatalf("wrong saved preference: %v", prefs)
		}
	}
}

func TestPlayerYearCanBeDisabledFromDefault(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	ctx := context.Background()
	id := common.ChatID{Value: -4242}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := h.setChatNotification(ctx, &CallbackQuery{}, id, common.ChatPlayerYear, false); err != nil {
		t.Fatal(err)
	}
	prefs, err := chats.NotifySettings(ctx, common.ScopeChat, id.Value)
	if err != nil {
		t.Fatal(err)
	}
	if on, exists := prefs[string(common.ChatPlayerYear)]; !exists || on {
		t.Fatalf("explicit off not stored: %+v", prefs)
	}
	if err := h.chatPreferenceCategoryMenu(ctx, sendTarget(id, nil), id, common.LocaleRU, "standings"); err != nil {
		t.Fatal(err)
	}
	if label := allButtonLabels(*calls)["cfg:pref:on:player_of_year"]; !strings.HasPrefix(label, "○ ") {
		t.Fatalf("toggle UI: %s", label)
	}
}

type failedPreferenceStore struct{ *fakeChats }

func (*failedPreferenceStore) SetNotifyEnabled(context.Context, common.NotifyScope, int64, string, bool) error {
	return errors.New("unavailable")
}

func TestPreferenceHistoryOnlyAfterPersistence(t *testing.T) {
	h, log, settings, _ := setupHistoryTest(t)
	ctx := t.Context()
	cb := notifyCallback("unused")
	original := h.Chats
	h.Chats = &failedPreferenceStore{original.(*fakeChats)}
	if err := h.setChatNotification(ctx, cb, settings.ChatID, common.ChatHolidayNewYear, true); err == nil || len(log.recorded) != 0 {
		t.Fatal("failed write recorded")
	}
	h.Chats = original
	for _, kind := range []common.ChatNotificationKind{common.ChatHolidayNewYear, common.ChatMarketOdds, common.ChatMarketLate, common.ChatModelOdds} {
		for _, on := range []bool{true, false} {
			count := len(log.recorded)
			for range 2 {
				if err := h.setChatNotification(ctx, cb, settings.ChatID, kind, on); err != nil {
					t.Fatal(err)
				}
			}
			if len(log.recorded) != count+1 {
				t.Fatalf("expected one change for %s", kind)
			}
		}
	}
}
