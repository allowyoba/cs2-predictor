package telegram

import (
	"context"
	"slices"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// startMsg always builds the same user id — every caller in this file
// checks who is shown a hub built for user 1, not whose id is used.
func startMsg() *Message {
	text := "/start"
	return &Message{Chat: Chat{ID: 1, Type: "private"}, From: &User{ID: 1}, Text: &text}
}

// Someone with no admin rights anywhere and no operator role must land
// straight on their personal dashboard — a hub offering two dead-end
// options they can't use would be pure friction.
func TestStartLanding_NoRolesGoesStraightToPersonalDashboard(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)

	if err := handler.handlePrivateMessage(context.Background(), startMsg()); err != nil {
		t.Fatal(err)
	}
	if chats.managedChatChecks != 0 {
		t.Fatalf("managed group checks = %d, want 0", chats.managedChatChecks)
	}
	body := findSendMessageText(t, *calls)
	if !strings.Contains(body, ru(t, "private.cabinet_choose")) || slicesContainLabel(buttonLabels(t, lastKeyboardCall(t, *calls)), ru(t, "hub.admin")) {
		t.Fatalf("expected the personal dashboard directly, not the hub, got %q", body)
	}
}

func TestDashboardManagerOpensSettings(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	userID := common.UserID{Value: 1}
	chatID := common.ChatID{Value: -1}
	if _, err := chats.Save(context.Background(), chat.Settings{ChatID: chatID, Title: "Test Chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := chats.RecordManaged(context.Background(), chatID, userID); err != nil {
		t.Fatal(err)
	}

	if err := handler.handlePrivateMessage(context.Background(), startMsg()); err != nil {
		t.Fatal(err)
	}
	body := findSendMessageText(t, *calls)
	if !strings.Contains(body, ru(t, "private.cabinet_choose")) {
		t.Fatalf("expected the shared personal screen, got %q", body)
	}
	labels := buttonLabels(t, lastKeyboardCall(t, *calls))
	if !slicesContainLabel(labels, ru(t, "dashboard.predictions")) || slicesContainLabel(labels, ru(t, "hub.admin")) {
		t.Fatal("management on home")
	}
	if err := handler.handleCallback(t.Context(), teamMatchPrivateCB(1, "d:settings")); err != nil {
		t.Fatal(err)
	}
	if !slicesContainLabel(buttonLabels(t, lastKeyboardCall(t, *calls)), ru(t, "hub.admin")) {
		t.Fatal("missing management")
	}
	if err := handler.handleCallback(t.Context(), teamMatchPrivateCB(1, "admin:open")); err != nil {
		t.Fatal(err)
	}
	labels = buttonLabels(t, lastKeyboardCall(t, *calls))
	if !slicesContainLabel(labels, ru(t, "settings.section_tournaments")) || slicesContainLabel(labels, ru(t, "hub.manage")) {
		t.Fatal("one group should open directly")
	}
	if slicesContainLabel(labels, ru(t, "hub.system")) {
		t.Fatalf("expected no system-tools button for a non-operator, got %v", labels)
	}
}

func TestStartLanding_RootOperatorReachesSystemToolsThroughManagement(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	handler.TeamMatchOperatorChatIDs = []int64{1}

	if err := handler.handlePrivateMessage(context.Background(), startMsg()); err != nil {
		t.Fatal(err)
	}
	labels := buttonLabels(t, lastKeyboardCall(t, *calls))
	for _, want := range []string{ru(t, "dashboard.profile"), ru(t, "private.settings")} {
		if !slicesContainLabel(labels, want) {
			t.Fatalf("expected button %q, got %v", want, labels)
		}
	}
	if err := handler.handleCallback(t.Context(), teamMatchPrivateCB(1, "d:settings")); err != nil {
		t.Fatal(err)
	}
	if !slicesContainLabel(buttonLabels(t, lastKeyboardCall(t, *calls)), ru(t, "hub.admin")) {
		t.Fatal("missing operator tools")
	}
	if err := handler.handleCallback(t.Context(), teamMatchPrivateCB(1, "admin:open")); err != nil {
		t.Fatal(err)
	}
	if labels := buttonLabels(t, lastKeyboardCall(t, *calls)); !slicesContainLabel(labels, ru(t, "hub.system")) {
		t.Fatalf("system tools missing: %v", labels)
	}
}

func TestSystemToolsMenu_DeniedForNonOperator(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)

	if err := handler.handleCallback(context.Background(), teamMatchPrivateCB(2, "ops:home")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastText(*calls), ru(t, "error.forbidden")) {
		t.Fatalf("expected forbidden reply for a non-operator, got %q", lastText(*calls))
	}
}

func TestSystemToolsMenu_RootSeesProviderStatusAndOperatorsButDelegateDoesNot(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	handler.TeamMatchOperatorChatIDs = []int64{1}
	handler.TeamMatchOperators = newFakeTeamMatchOperatorRepo()
	handler.TeamMatchOperators.(*fakeTeamMatchOperatorRepo).appointed[2] = true

	if err := handler.handleCallback(context.Background(), teamMatchPrivateCB(1, "ops:home")); err != nil {
		t.Fatal(err)
	}
	rootLabels := buttonLabels(t, lastKeyboardCall(t, *calls))
	if !slicesContainLabel(rootLabels, ru(t, "hub.provider_status")) {
		t.Fatalf("expected the provider-status button for a root operator, got %v", rootLabels)
	}
	if !slicesContainLabel(rootLabels, ru(t, "hub.host_status")) {
		t.Fatalf("expected the host-status button for a root operator, got %v", rootLabels)
	}

	*calls = nil
	if err := handler.handleCallback(context.Background(), teamMatchPrivateCB(2, "ops:home")); err != nil {
		t.Fatal(err)
	}
	delegateLabels := buttonLabels(t, lastKeyboardCall(t, *calls))
	if slicesContainLabel(delegateLabels, ru(t, "hub.provider_status")) {
		t.Fatalf("expected no provider-status button for a delegated (non-root) operator, got %v", delegateLabels)
	}
	if slicesContainLabel(delegateLabels, ru(t, "hub.host_status")) {
		t.Fatalf("expected no host-status button for a delegated (non-root) operator, got %v", delegateLabels)
	}
	if !slicesContainLabel(delegateLabels, ru(t, "hub.team_matches")) {
		t.Fatalf("expected a delegated operator to still see team-match review, got %v", delegateLabels)
	}
}

func TestDashboardHasFixedRowsAndRejectsRetiredButtons(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	if err := handler.handlePrivateMessage(t.Context(), startMsg()); err != nil {
		t.Fatal(err)
	}
	keys, _ := findKeyboardButtons(*calls)
	if !slices.Equal(keys, []string{"d:matches", "d:predictions", "d:rank", "d:events", "d:profile", "d:settings"}) {
		t.Fatalf("dashboard: %v", keys)
	}
	for _, old := range []string{"noop", "hub:outbox:replay", "hub:provider_status", "duel:home", "season:month", "hub:personal", "hub:manage", "pstats:menu", "hub:root"} {
		*calls = nil
		if err := handler.handleCallback(t.Context(), teamMatchPrivateCB(1, old)); err != nil {
			t.Fatal(err)
		}
		if len(*calls) != 1 || (*calls)[0]["__method"] != "answerCallbackQuery" || (*calls)[0]["text"] != ru(t, "dashboard.expired") {
			t.Fatal("retired button changed the message")
		}
	}
}

// TestProviderStatusView_OffersBackToSystemTools is a regression test for
// another dead end reported from production: opening provider status from
// the system-tools panel rendered no keyboard at all, so there was no way
// back short of retyping /start.
func TestProviderStatusView_OffersBackToSystemTools(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	handler.TeamMatchOperatorChatIDs = []int64{1}

	if err := handler.handleCallback(context.Background(), teamMatchPrivateCB(1, "ops:provider_status")); err != nil {
		t.Fatal(err)
	}
	cds, _ := findKeyboardButtons([]map[string]any{lastKeyboardCall(t, *calls)})
	if !containsPrefix(cds, "ops:home") {
		t.Fatalf("expected a back-to-system-tools button, got %v", cds)
	}
}

// TestListTeamMatchOperators_OffersBackToSystemTools covers the same dead
// end for the operator roster screen.
func TestListTeamMatchOperators_OffersBackToSystemTools(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	handler.TeamMatchOperatorChatIDs = []int64{1}
	handler.TeamMatchOperators = newFakeTeamMatchOperatorRepo()

	if err := handler.handleCallback(context.Background(), teamMatchPrivateCB(1, "ops:team_match_operators")); err != nil {
		t.Fatal(err)
	}
	cds, _ := findKeyboardButtons([]map[string]any{lastKeyboardCall(t, *calls)})
	if !containsPrefix(cds, "ops:home") {
		t.Fatalf("expected a back-to-system-tools button, got %v", cds)
	}
}

func slicesContainLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

// lastKeyboardCall returns the most recent recorded call that actually
// carries a reply_markup — skips the trailing bare answerCallbackQuery ack
// every callback-driven screen ends with.
func lastKeyboardCall(t *testing.T, calls []map[string]any) map[string]any {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		if _, ok := calls[i]["reply_markup"]; ok {
			return calls[i]
		}
	}
	t.Fatalf("no recorded call carried a reply_markup: %+v", calls)
	return nil
}

func TestManagerBackReturnsToPickerOrSettings(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	user := common.UserID{Value: 1}
	tap := func(data string) []string {
		t.Helper()
		*calls = nil
		if err := h.handleCallback(t.Context(), teamMatchPrivateCB(1, data)); err != nil {
			t.Fatal(err)
		}
		keys, _ := findKeyboardButtons(*calls)
		return keys
	}
	for _, n := range []int64{-1, -2} {
		id := common.ChatID{Value: n}
		chats.settings[n] = chat.Settings{ChatID: id, Active: true, Title: "Group", Locale: common.LocaleRU}
		chats.managed[[2]int64{n, user.Value}] = true
		keys := tap("admin:open")
		if n == -2 {
			if !slices.Contains(keys, cbManageOpen(id)) {
				t.Fatal("missing picker")
			}
			keys = tap(cbManageOpen(id))
		}
		if !slices.Contains(keys, "admin:return") {
			t.Fatal("missing group exit")
		}
		keys = tap(chatScope(id).prefix() + "admin:return")
		if n == -1 && !slices.Contains(keys, "d:home") {
			t.Fatal("single group loops back to itself")
		}
		if n == -2 && !slices.Contains(keys, cbManageOpen(id)) {
			t.Fatal("lost group picker")
		}
	}
}
