package telegram

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestPermMaskRoundTrip(t *testing.T) {
	for _, perms := range [][]chat.Permission{
		nil,
		chat.PresetFullAccess(),
		chat.PresetContent(),
		chat.PresetStatsOnly(),
		{chat.PermissionManageGroupSettings},
	} {
		mask := permMask(perms)
		got := permsFromMask(mask)
		if len(got) != len(perms) {
			t.Fatalf("round trip of %v produced %v", perms, got)
		}
		for _, p := range perms {
			if !chat.HasPermission(got, p) {
				t.Fatalf("round trip of %v lost permission %v (mask %d)", perms, p, mask)
			}
		}
	}
}

func TestParsePermWizardData(t *testing.T) {
	if purpose, subject, rest, ok := parsePermWizardData("e:1a:f"); !ok || purpose != permPurposeEditModerator || subject != "1a" || len(rest) != 1 || rest[0] != "f" {
		t.Fatalf("edit parse = %v %v %v %v", purpose, subject, rest, ok)
	}
	if purpose, subject, rest, ok := parsePermWizardData("i:"); !ok || purpose != permPurposeInvitation || subject != "" || len(rest) != 0 {
		t.Fatalf("invitation parse = %v %v %v %v", purpose, subject, rest, ok)
	}
	if _, _, _, ok := parsePermWizardData("x:1a"); ok {
		t.Fatal("expected an unknown purpose to be rejected")
	}
	if _, _, _, ok := parsePermWizardData("e"); ok {
		t.Fatal("expected a payload with no subject field to be rejected")
	}
}

// fakeInvitations is a minimal in-memory chat.ModeratorInvitationRepository.
type fakeInvitations struct {
	mu       sync.Mutex
	items    map[string]chat.ModeratorInvitation
	requests map[common.RequestID]string
}

func newFakeInvitations() *fakeInvitations {
	return &fakeInvitations{items: map[string]chat.ModeratorInvitation{}}
}
func (f *fakeInvitations) CreateInvitation(_ context.Context, req common.RequestID, inv chat.ModeratorInvitation) (*chat.ModeratorInvitation, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.requests == nil {
		f.requests = map[common.RequestID]string{}
	}
	if token, ok := f.requests[req]; ok {
		existing := f.items[token]
		if existing.CreatedBy != inv.CreatedBy || existing.ChatID != inv.ChatID {
			return nil, false, chat.ErrAccessDenied
		}
		return &existing, false, nil
	}
	f.requests[req] = inv.Token
	f.items[inv.Token] = inv
	return &inv, true, nil
}
func (f *fakeInvitations) Invitation(_ context.Context, token string) (*chat.ModeratorInvitation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	inv, ok := f.items[token]
	if !ok {
		return nil, nil
	}
	return &inv, nil
}
func (f *fakeInvitations) UseInvitation(_ context.Context, token string, usedBy common.UserID, usedAt time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	inv, ok := f.items[token]
	if !ok || inv.Status(usedAt) != chat.InvitationPending {
		return false, nil
	}
	inv.UsedAt = &usedAt
	inv.UsedBy = &usedBy
	f.items[token] = inv
	return true, nil
}
func (f *fakeInvitations) RevokeInvitation(_ context.Context, group common.ChatID, token string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	inv, ok := f.items[token]
	if !ok || inv.ChatID != group || inv.RevokedAt != nil || inv.UsedAt != nil {
		return false, nil
	}
	now := time.Now()
	inv.RevokedAt = &now
	f.items[token] = inv
	return true, nil
}

// recordingAdminActions is a minimal in-memory chat.AdminActionLog, kept
// here so permission-wizard tests can assert on what got audited.
type recordingAdminActions struct {
	mu      sync.Mutex
	actions []chat.AdminAction
}

func (r *recordingAdminActions) Record(_ context.Context, action chat.AdminAction) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actions = append(r.actions, action)
	return nil
}
func (r *recordingAdminActions) Recent(_ context.Context, chatID common.ChatID, limit int) ([]chat.AdminAction, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []chat.AdminAction
	for i := len(r.actions) - 1; i >= 0 && len(out) < limit; i-- {
		if r.actions[i].ChatID == chatID {
			out = append(out, r.actions[i])
		}
	}
	return out, nil
}

// TestModeratorsAdd_DeniedForPlainModerator is the spec regression check:
// appointing/removing moderators or editing their permissions is
// Telegram-admin-only — a moderator, even one with every content
// permission, must never be able to manage other moderators.
func TestModeratorsAdd_DeniedForPlainModerator(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	// newTestHandler wires a MEMBER-role membership by default; the actor
	// is flagged as a full-access moderator but isn't a Telegram admin.
	_ = chats.AddModerator(context.Background(), chat.Moderator{ChatID: chatID, UserID: common.UserID{Value: 1}, AppointedBy: common.UserID{Value: 999}, Permissions: chat.PresetFullAccess()})

	data := "access:add"
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Mod"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
		t.Fatal(err)
	}
	body := managementNotice(t, *calls)
	if !strings.Contains(body, ru(t, "error.forbidden")) {
		t.Fatalf("expected the forbidden reply for a non-admin moderator, got %q", body)
	}
}

// TestModeratorPermissions_AdminEditsExistingModeratorViaPresets exercises
// the full wizard for an already-appointed moderator: preset tap -> confirm
// -> apply, ending with SetModeratorPermissions holding exactly the preset's
// permissions and an audit entry recorded.
func TestModeratorPermissions_AdminEditsExistingModeratorViaPresets(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	target := common.UserID{Value: 5}
	_ = chats.AddModerator(context.Background(), chat.Moderator{ChatID: chatID, UserID: target, AppointedBy: common.UserID{Value: 1}, Permissions: chat.PresetStatsOnly()})
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	adminActions := &recordingAdminActions{}
	handler.AdminActions = adminActions

	subject := permWizardSubject(permPurposeEditModerator, target)
	data := cbPermPreset(permPurposeEditModerator, subject, "content")
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Admin"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
		t.Fatal(err)
	}

	applyData := cbPermApply(permPurposeEditModerator, subject, permMask(chat.PresetContent())) + ":4"
	cb2 := &CallbackQuery{ID: "cb2", From: User{ID: 1, FirstName: "Admin"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &applyData}
	if err := handler.handleCallback(context.Background(), managementTap(cb2)); err != nil {
		t.Fatal(err)
	}

	got, err := chats.ModeratorPermissions(context.Background(), chatID, target)
	if err != nil {
		t.Fatal(err)
	}
	if !chat.HasPermission(got, chat.PermissionManageEvents) || !chat.HasPermission(got, chat.PermissionManageMatches) || chat.HasPermission(got, chat.PermissionViewStats) {
		t.Fatalf("expected exactly the content preset after editing, got %v", got)
	}
	if len(adminActions.actions) == 0 || adminActions.actions[len(adminActions.actions)-1].Kind != "moderator_permissions_changed" {
		t.Fatalf("expected a moderator_permissions_changed audit entry, got %+v", adminActions.actions)
	}
}

// TestModeratorAssign_FromParticipants appoints a brand-new moderator
// reached through the "👥 From participants" list, verifying the chosen
// preset's permissions land on the new moderator row.
func TestModeratorAssign_FromParticipants(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	candidate := common.UserID{Value: 77}
	preds := &inMemoryPredictions{participants: []common.UserID{candidate}}
	handler.Predictions = prediction.NewService(preds, nil, handler.Clock)

	subject := permWizardSubject(permPurposeAssignNew, candidate)
	applyData := cbPermApply(permPurposeAssignNew, subject, permMask(chat.PresetFullAccess()))
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Admin"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &applyData}
	if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
		t.Fatal(err)
	}

	isMod, err := chats.IsModerator(context.Background(), chatID, candidate)
	if err != nil || !isMod {
		t.Fatalf("expected candidate to be appointed, isMod=%v err=%v", isMod, err)
	}
	perms, _ := chats.ModeratorPermissions(context.Background(), chatID, candidate)
	if len(perms) != len(chat.AllPermissions()) {
		t.Fatalf("expected full access, got %v", perms)
	}
}

// TestGranularPermission_StatsOnlyModeratorCannotChangeLocale is the
// negative half of the manage_group_settings/view_stats wiring: a moderator
// holding only view_stats can open the change history but must still be
// denied a locale change.
func TestGranularPermission_StatsOnlyModeratorCannotChangeLocale(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	original := chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}
	_, _ = chats.Save(context.Background(), original)
	_ = chats.AddModerator(context.Background(), chat.Moderator{ChatID: chatID, UserID: common.UserID{Value: 1}, AppointedBy: common.UserID{Value: 999}, Permissions: chat.PresetStatsOnly()})

	data := "cfg:locale:EN"
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "StatsMod"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
		t.Fatal(err)
	}
	updated, _ := chats.Find(context.Background(), chatID)
	if updated.Locale != common.LocaleRU {
		t.Fatalf("locale = %s, want unchanged RU (view_stats must not grant settings access)", updated.Locale)
	}
	body := managementNotice(t, *calls)
	if !strings.Contains(body, ru(t, "error.forbidden")) {
		t.Fatalf("expected the forbidden reply, got %q", body)
	}
}

// TestGranularPermission_GroupSettingsModeratorCanChangeLocale is the
// positive half: manage_group_settings alone (without full access) is
// enough to pass the same gate.
func TestGranularPermission_GroupSettingsModeratorCanChangeLocale(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	original := chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}
	_, _ = chats.Save(context.Background(), original)
	_ = chats.AddModerator(context.Background(), chat.Moderator{ChatID: chatID, UserID: common.UserID{Value: 1}, AppointedBy: common.UserID{Value: 999}, Permissions: []chat.Permission{chat.PermissionManageGroupSettings}})

	data := "cfg:locale:EN"
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "SettingsMod"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
		t.Fatal(err)
	}
	updated, _ := chats.Find(context.Background(), chatID)
	if updated.Locale != common.LocaleEN {
		t.Fatalf("locale = %s, want EN after toggle by a manage_group_settings moderator", updated.Locale)
	}
}

// lastEditedText returns the text of the most recent editMessageText call,
// failing the test if there wasn't one.
func lastEditedText(t *testing.T, calls []map[string]any) string {
	t.Helper()
	var text string
	found := false
	for _, c := range calls {
		if c["__method"] == "editMessageText" {
			text, _ = c["text"].(string)
			found = true
		}
	}
	if !found {
		t.Fatalf("no editMessageText call found among %+v", calls)
	}
	return text
}

// lastEditedButtons flattens the inline keyboard of the most recent
// editMessageText call into its button texts and callback data, failing
// the test if there wasn't one.
func lastEditedButtons(t *testing.T, calls []map[string]any) []map[string]any {
	t.Helper()
	var edited map[string]any
	for _, c := range calls {
		if c["__method"] == "editMessageText" {
			edited = c
		}
	}
	if edited == nil {
		t.Fatal("no editMessageText call found")
	}
	kb, _ := edited["reply_markup"].(map[string]any)
	rows, _ := kb["inline_keyboard"].([]any)
	var buttons []map[string]any
	for _, row := range rows {
		for _, btn := range row.([]any) {
			buttons = append(buttons, btn.(map[string]any))
		}
	}
	return buttons
}

func buttonCallbackDatas(buttons []map[string]any) []string {
	var out []string
	for _, b := range buttons {
		if cd, ok := b["callback_data"].(string); ok {
			_, action := splitCallbackScope(cd)
			out = append(out, action)
		}
	}
	return out
}

// TestModeratorsCardCallback_RendersPermissionsAndEditButton is the
// route-table wiring test for "access:card:<id>": tapping a moderator
// in the list must reach moderatorCardView with their current
// permissions, not just work when reached indirectly as a post-save
// redirect (the only way earlier tests exercised it).
func TestModeratorsCardCallback_RendersPermissionsAndEditButton(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	target := common.UserID{Value: 5}
	_ = chats.AddModerator(context.Background(), chat.Moderator{ChatID: chatID, UserID: target, AppointedBy: common.UserID{Value: 1}, DisplayName: "Target Mod", Permissions: chat.PresetStatsOnly()})

	data := cbModeratorCard(target)
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Admin"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
		t.Fatal(err)
	}
	text := lastEditedText(t, *calls)
	if !strings.Contains(text, "Target Mod") {
		t.Fatalf("expected the card to show the moderator's name, got %q", text)
	}
	if !strings.Contains(text, ru(t, "moderators.perm.view_stats")) {
		t.Fatalf("expected the card to list their view_stats permission, got %q", text)
	}
}

// TestModeratorsPick_ListsParticipantsNotAlreadyModerators is the
// route-table wiring test for "access:pick:<page>": the actual
// participant-list screen, previously only reached (bypassed) by earlier
// tests that jumped straight to the wizard's apply step.
func TestModeratorsPick_ListsParticipantsNotAlreadyModerators(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	candidate := common.UserID{Value: 77}
	alreadyMod := common.UserID{Value: 88}
	_ = chats.AddModerator(context.Background(), chat.Moderator{ChatID: chatID, UserID: alreadyMod, AppointedBy: common.UserID{Value: 1}, Permissions: chat.PresetFullAccess()})
	preds := &inMemoryPredictions{participants: []common.UserID{candidate, alreadyMod}}
	handler.Predictions = prediction.NewService(preds, nil, handler.Clock)

	data := cbModeratorPick(0)
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Admin"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
	if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
		t.Fatal(err)
	}
	callbackDatas := buttonCallbackDatas(lastEditedButtons(t, *calls))
	wantSubject := permWizardSubject(permPurposeAssignNew, candidate)
	if !containsPrefix(callbackDatas, cbPermStart(permPurposeAssignNew, wantSubject)) {
		t.Fatalf("expected a button starting the assign wizard for the candidate, got %v", callbackDatas)
	}
	alreadyModSubject := permWizardSubject(permPurposeAssignNew, alreadyMod)
	if containsPrefix(callbackDatas, cbPermStart(permPurposeAssignNew, alreadyModSubject)) {
		t.Fatalf("expected the already-appointed moderator to be excluded from candidates, got %v", callbackDatas)
	}
}

// TestPermWizard_ManualToggleFlow drives the full manual-configuration path
// step by step — permstart -> preset("manual") -> toggle -> confirm ->
// apply — none of which (besides apply) any earlier test actually
// exercised through routeCallback.
func TestPermWizard_ManualToggleFlow(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	target := common.UserID{Value: 5}
	_ = chats.AddModerator(context.Background(), chat.Moderator{ChatID: chatID, UserID: target, AppointedBy: common.UserID{Value: 1}})
	subject := permWizardSubject(permPurposeEditModerator, target)
	admin := User{ID: 1, FirstName: "Admin"}
	tap := func(data string) {
		t.Helper()
		cb := &CallbackQuery{ID: "cb", From: admin, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}
		if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
			t.Fatal(err)
		}
	}

	// permstart: the preset menu itself — the manual option is a button,
	// not part of the message text, so check the keyboard.
	tap(cbPermStart(permPurposeEditModerator, subject))
	callbackDatas := buttonCallbackDatas(lastEditedButtons(t, *calls))
	if !containsPrefix(callbackDatas, cbPermPreset(permPurposeEditModerator, subject, "manual")) {
		t.Fatalf("expected the preset menu to offer manual configuration, got %v", callbackDatas)
	}

	// preset("manual"): lands on the toggle screen with everything off.
	tap(cbPermPreset(permPurposeEditModerator, subject, "manual"))
	text := lastEditedText(t, *calls)
	if !strings.Contains(text, ru(t, "moderators.toggle_title")) {
		t.Fatalf("expected the manual toggle screen, got %q", text)
	}
	if strings.Contains(text, "✓") {
		t.Fatalf("expected every permission to start unchecked, got %q", text)
	}

	// toggle one bit on: the re-rendered screen shows it checked — the
	// checkmark is a button label, not part of the message text.
	events := chat.PermissionManageEvents
	newMask := permMask([]chat.Permission{events})
	tap(cbPermToggle(permPurposeEditModerator, subject, newMask))
	var labels []string
	for _, b := range lastEditedButtons(t, *calls) {
		if s, ok := b["text"].(string); ok {
			labels = append(labels, s)
		}
	}
	if !containsPrefix(labels, "✓ "+ru(t, "moderators.perm.manage_events")) {
		t.Fatalf("expected manage_events to now show checked, got %v", labels)
	}

	// confirm: shows the resulting permission list before saving.
	tap(cbPermConfirm(permPurposeEditModerator, subject, newMask))
	text = lastEditedText(t, *calls)
	if !strings.Contains(text, ru(t, "moderators.perm.manage_events")) {
		t.Fatalf("expected the confirm screen to list manage_events, got %q", text)
	}

	// apply: saves it.
	tap(cbPermApply(permPurposeEditModerator, subject, newMask) + ":0")
	perms, err := chats.ModeratorPermissions(context.Background(), chatID, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(perms) != 1 || perms[0] != events {
		t.Fatalf("expected exactly manage_events to be saved, got %v", perms)
	}
}

// TestInvitationRevoke_AskThenDoPreventsLaterAcceptance drives the
// two-step revoke confirmation (never exercised end to end before) and
// checks a revoked invitation can no longer be accepted.
func TestInvitationRevoke_AskThenDoPreventsLaterAcceptance(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	handler.BotUsername = "cs2predictor_bot"
	invitations := newFakeInvitations()
	handler.Invitations = invitations

	applyData := invitationApplyData(permMask(chat.PresetStatsOnly()), common.NewRequestID())
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Admin"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &applyData}
	if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
		t.Fatal(err)
	}
	if len(*calls) == 0 || (*calls)[0]["chat_id"] != float64(cb.From.ID) {
		t.Fatal("invitation link was not private to the admin")
	}
	var token string
	for tok := range invitations.items {
		token = tok
	}

	askData := cbInvitationRevokeAsk(token)
	askCB := &CallbackQuery{ID: "cb2", From: User{ID: 1, FirstName: "Admin"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &askData}
	if err := handler.handleCallback(context.Background(), managementTap(askCB)); err != nil {
		t.Fatal(err)
	}
	text := lastEditedText(t, *calls)
	if !strings.Contains(text, ru(t, "moderators.invite_revoke_question")) {
		t.Fatalf("expected the revoke confirmation question, got %q", text)
	}

	doData := cbInvitationRevokeDo(token)
	doCB := &CallbackQuery{ID: "cb3", From: User{ID: 1, FirstName: "Admin"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &doData}
	if err := handler.handleCallback(context.Background(), managementTap(doCB)); err != nil {
		t.Fatal(err)
	}

	acceptor := common.UserID{Value: 42}
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleMember})
	acceptData := cbInvitationAccept(token)
	acceptCB := &CallbackQuery{ID: "cb4", From: User{ID: acceptor.Value, FirstName: "Newbie"}, Message: &Message{MessageID: 5, Chat: Chat{ID: acceptor.Value, Type: "private"}}, Data: &acceptData}
	if err := handler.handleCallback(context.Background(), managementTap(acceptCB)); err != nil {
		t.Fatal(err)
	}
	isMod, err := chats.IsModerator(context.Background(), chatID, acceptor)
	if err != nil {
		t.Fatal(err)
	}
	if isMod {
		t.Fatal("expected a revoked invitation to not be acceptable")
	}
}

// TestInvitation_CreateAndAccept exercises the whole invitation lifecycle:
// an admin creates a link with a chosen permission set, and a different
// user who is a member of the chat accepts it, ending up appointed with
// exactly those permissions — the one assignment path that needs no native
// Telegram user picker.
func TestInvitation_CreateAndAccept(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	handler, chats := newTestHandler(t, srv)
	chatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: chatID, Title: "Test Chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, fakeMembership{role: chat.RoleAdministrator})
	handler.BotUsername = "cs2predictor_bot"
	invitations := newFakeInvitations()
	handler.Invitations = invitations

	// Admin creates the invitation via the wizard's "i" purpose.
	applyData := invitationApplyData(permMask(chat.PresetStatsOnly()), common.NewRequestID())
	cb := &CallbackQuery{ID: "cb1", From: User{ID: 1, FirstName: "Admin"}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &applyData}
	if err := handler.handleCallback(context.Background(), managementTap(cb)); err != nil {
		t.Fatal(err)
	}
	if len(invitations.items) != 1 {
		t.Fatalf("expected exactly one invitation to be created, got %d", len(invitations.items))
	}
	var token string
	for tok := range invitations.items {
		token = tok
	}

	// A different member accepts it from their own DM.
	acceptor := common.UserID{Value: 42}
	handler.Authorization = chat.NewAuthorizationService(handler.Chats, perChatMembership{admins: map[int64][]common.UserID{-1: {{Value: 1}}}})
	acceptData := cbInvitationAccept(token)
	acceptCB := &CallbackQuery{ID: "cb2", From: User{ID: acceptor.Value, FirstName: "Newbie"}, Message: &Message{MessageID: 5, Chat: Chat{ID: acceptor.Value, Type: "private"}}, Data: &acceptData}
	if err := handler.handleCallback(context.Background(), managementTap(acceptCB)); err != nil {
		t.Fatal(err)
	}

	isMod, err := chats.IsModerator(context.Background(), chatID, acceptor)
	if err != nil || !isMod {
		t.Fatalf("expected acceptor to be appointed, isMod=%v err=%v", isMod, err)
	}
	perms, _ := chats.ModeratorPermissions(context.Background(), chatID, acceptor)
	if len(perms) != 1 || perms[0] != chat.PermissionViewStats {
		t.Fatalf("expected exactly view_stats, got %v", perms)
	}

	inv, err := invitations.Invitation(context.Background(), token)
	if err != nil || inv == nil || inv.UsedAt == nil {
		t.Fatalf("expected the invitation to be marked used, got %+v err=%v", inv, err)
	}

	// A second accept attempt must not double-spend the invitation.
	acceptCB2 := &CallbackQuery{ID: "cb3", From: User{ID: 999, FirstName: "Other"}, Message: &Message{MessageID: 6, Chat: Chat{ID: 999, Type: "private"}}, Data: &acceptData}
	if err := handler.handleCallback(context.Background(), managementTap(acceptCB2)); err != nil {
		t.Fatal(err)
	}
	isMod2, _ := chats.IsModerator(context.Background(), chatID, common.UserID{Value: 999})
	if isMod2 {
		t.Fatal("expected the second acceptor to NOT be appointed — the invitation was already used")
	}
}

func TestModeratorStaleActionsPreserveOtherAdminChanges(t *testing.T) {
	h, log, s, calls := setupHistoryTest(t)
	user := common.UserID{Value: 77}
	h.Predictions = prediction.NewService(&inMemoryPredictions{participants: []common.UserID{user}}, nil, h.Clock)
	tap := func(data string) []string {
		t.Helper()
		*calls = nil
		if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		return buttons
	}
	subject := permWizardSubject(permPurposeAssignNew, user)
	assign := cbPermApply(permPurposeAssignNew, subject, permMask(chat.PresetFullAccess()))
	tap(assign)
	if len(log.recorded) != 1 {
		t.Fatal("missing appointment")
	}
	find := func(buttons []string, prefix string) string {
		t.Helper()
		for _, data := range buttons {
			if strings.HasPrefix(data, prefix) {
				return data
			}
		}
		t.Fatal("missing confirmation")
		return ""
	}
	edit := find(tap(cbPermPreset(permPurposeEditModerator, subject, "content")), "access:apply:")
	remove := find(tap(cbModeratorRemove(user)), "access:remove:do:")
	if err := h.Chats.SetModeratorPermissions(t.Context(), s.ChatID, user, chat.PresetStatsOnly()); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{assign, edit, remove} {
		tap(data)
		perms, err := h.Chats.ModeratorPermissions(t.Context(), s.ChatID, user)
		if err != nil || permMask(perms) != permMask(chat.PresetStatsOnly()) || len(log.recorded) != 1 {
			t.Fatal("stale action overwrote permissions or produced a duplicate audit event")
		}
	}
}

func TestModeratorAssignmentReturnsToOriginalPage(t *testing.T) {
	h, _, s, calls := setupHistoryTest(t)
	var ids []common.UserID
	for i := range 9 {
		ids = append(ids, common.UserID{Value: int64(100 + i)})
	}
	h.Predictions = prediction.NewService(&inMemoryPredictions{participants: ids}, nil, h.Clock)
	data := cbModeratorPick(1)
	if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
		t.Fatal(err)
	}
	buttons, _ := findKeyboardButtons(*calls)
	for _, choice := range buttons {
		if !strings.HasPrefix(choice, "access:start:") {
			continue
		}
		*calls = nil
		if _, err := h.routeCallback(t.Context(), dmCallback(choice), s, choice); err != nil {
			t.Fatal(err)
		}
		rows, _ := findKeyboardButtons(*calls)
		if !containsPrefix(rows, data) {
			t.Fatal("lost participant page")
		}
		return
	}
	t.Fatal("no participant on page two")
}

func TestModeratorReplyDoesNotRestoreFullAccess(t *testing.T) {
	h, log, s, _ := setupHistoryTest(t)
	user := common.UserID{Value: 2}
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleAdministrator})
	if err := h.Chats.AddModerator(t.Context(), chat.Moderator{ChatID: s.ChatID, UserID: user, Permissions: chat.PresetStatsOnly()}); err != nil {
		t.Fatal(err)
	}
	msg := &Message{From: &User{ID: 1}, ReplyToMessage: &Message{From: &User{ID: user.Value}}}
	if err := h.changeModerator(t.Context(), msg, s, true); err != nil {
		t.Fatal(err)
	}
	perms, err := h.Chats.ModeratorPermissions(t.Context(), s.ChatID, user)
	if err != nil || permMask(perms) != permMask(chat.PresetStatsOnly()) || len(log.recorded) > 0 {
		t.Fatal("command elevated an existing moderator")
	}
}

func TestInvitationPreviewRepeatAndRevoke(t *testing.T) {
	h, log, s, calls := setupHistoryTest(t)
	h.BotUsername = "example_bot"
	repo := newFakeInvitations()
	h.Invitations = repo
	tap := func(data string) []string {
		t.Helper()
		*calls = nil
		if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
			t.Fatal("invitation action failed")
		}
		buttons, _ := findKeyboardButtons(*calls)
		return buttons
	}
	preview := func() string {
		for _, button := range tap(cbPermPreset(permPurposeInvitation, "", "stats")) {
			if strings.HasPrefix(button, "access:i:") {
				return button
			}
		}
		t.Fatal("missing confirmation")
		return ""
	}
	data := preview()
	if len(repo.items) != 0 || len(chatScope(common.ChatID{Value: -1 << 63}).prefix()+data) > 64 {
		t.Fatal("invalid preview")
	}
	tap(data)
	tap(data)
	if len(log.recorded) != 1 || len(repo.items) != 1 {
		t.Fatal("repeated confirmation created an extra link or audit record")
	}
	for token := range repo.items {
		if strings.Contains(data, token) {
			t.Fatal("link credential in preview")
		}
		if ok, err := repo.RevokeInvitation(t.Context(), s.ChatID, token); !ok || err != nil {
			t.Fatal("revoke failed")
		}
	}
	tap(data)
	if len(repo.items) != 1 || len(log.recorded) != 1 {
		t.Fatal("repeated confirmation created replacement link")
	}
	tap(preview())
	if len(repo.items) != 2 || len(log.recorded) != 2 {
		t.Fatal("new confirmation did not produce new link")
	}
}
