package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestStalePanelKeepsOtherSessionAndExplainsAccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		role   chat.MemberRole
		active bool
		err    error
		result string
	}{
		{"left", chat.RoleLeft, true, nil, "denied"},
		{"demoted", chat.RoleMember, true, nil, "denied"},
		{"inactive", chat.RoleMember, false, nil, "denied"},
		{"membershipUnavailable", "", true, errors.New("membership unavailable"), "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, chats := newTestHandler(t, server)
			m := app.NewMetrics(prometheus.NewRegistry())
			h.Metrics = m
			h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: tc.role, err: tc.err})
			group := common.ChatID{Value: -31}
			actor := common.UserID{Value: 42}
			chats.settings[group.Value] = chat.Settings{ChatID: group, Active: tc.active, Locale: common.LocaleRU, Title: "Hidden group"}
			if err := chats.SetDMSession(t.Context(), actor, common.ChatID{Value: -32}); err != nil {
				t.Fatal(err)
			}
			data := chatScope(group).prefix() + "cfg:root"
			cb := &CallbackQuery{ID: "tap", From: User{ID: actor.Value}, Message: &Message{Chat: Chat{ID: actor.Value, Type: "private"}, MessageID: 23}, Data: &data}
			err := h.handleCallback(t.Context(), cb)
			if !errors.Is(err, tc.err) {
				t.Error("membership failure was lost")
			}
			if chats.dmSessions[actor.Value] != -32 {
				t.Fatal("unavailable panel changed active group")
			}
			raw, _ := json.Marshal(*calls)
			if strings.Contains(string(raw), "Hidden group") || strings.Contains(string(raw), chatScope(group).prefix()) || strings.Contains(string(raw), ru(t, "private.cabinet_choose")) {
				t.Error("opened unrelated cabinet or retained stale chat")
			}
			notice := "callback.group_unavailable"
			if tc.role == chat.RoleMember && tc.active {
				notice = "error.forbidden"
			}
			if tc.err == nil && (!strings.Contains(string(raw), ru(t, notice)) || !strings.Contains(string(raw), "d:home")) {
				t.Error("missing access notice or unscoped way back")
			}
			if testutil.ToFloat64(m.Navigation.WithLabelValues("private", "settings", tc.result)) != 1 || testutil.ToFloat64(m.Navigation.WithLabelValues("private", "settings", "ok")) != 0 {
				t.Error("unavailable panel counted as success")
			}
		})
	}
}

func TestExpiredButtonGetsOnePrivateAnswer(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	m := app.NewMetrics(prometheus.NewRegistry())
	h.Metrics = m
	id := common.ChatID{Value: -32}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU}
	data := "obsolete:private-payload"
	cb := &CallbackQuery{ID: "tap", From: User{ID: 42}, Message: &Message{Chat: Chat{ID: id.Value, Type: "supergroup"}, MessageID: 24}, Data: &data}
	if err := h.handleCallback(context.Background(), cb); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0]["__method"] != "answerCallbackQuery" {
		t.Error("expired button posted into a group or answered twice")
	}
	if testutil.ToFloat64(m.Navigation.WithLabelValues("group", "other", "invalid")) != 1 || testutil.ToFloat64(m.Navigation.WithLabelValues("group", "other", "ok")) != 0 {
		t.Error("expired button counted as success")
	}
}

func privateCallbackAlert(t *testing.T, calls []map[string]any) string {
	t.Helper()
	if len(calls) != 1 || calls[0]["__method"] != "answerCallbackQuery" || calls[0]["show_alert"] != true || calls[0]["callback_query_id"] == "" {
		t.Fatal("expected one private alert and no posts to the group")
	}
	return recordedText(calls[0])
}

func TestNavigationDeepLinksUseOnlyFixedSections(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	id := common.ChatID{Value: -1}
	chats.settings[-1] = chat.Settings{ChatID: id, Active: true, Title: "Hidden group", Locale: common.LocaleRU}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleLeft})
	h.Scoring = &fakeDuelStore{}
	for _, tc := range []struct{ payload, section, result string }{
		{"admin_-1", "manage", "denied"},
		{"stats_-1", "stats", "denied"},
		{"stats_bad-private-payload", "stats", "invalid"},
		{"pstats_-1_not-an-event", "results", "invalid"},
		{"player_-1", "day", "denied"},
		{"invite_missing-private-payload", "invite", "invalid"},
		{"duel_invalid-private-payload", "duel", "invalid"},
		{"unknown_private-payload", "", ""},
	} {
		t.Run(tc.section+"-"+tc.result, func(t *testing.T) {
			*calls = nil
			m := app.NewMetrics(prometheus.NewRegistry())
			h.Metrics = m
			text := "/start " + tc.payload
			err := h.handlePrivateMessage(t.Context(), &Message{Chat: Chat{ID: 42, Type: "private"}, From: &User{ID: 42}, Text: &text})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(*calls)
			if strings.Contains(string(raw), "Hidden group") || strings.Contains(string(raw), "private-payload") {
				t.Fatal("link exposed private context")
			}
			if tc.section == "" {
				if testutil.CollectAndCount(m.Navigation) != 0 {
					t.Fatal("unrecognized payload recorded")
				}
			} else if testutil.CollectAndCount(m.Navigation) != 1 || testutil.ToFloat64(m.Navigation.WithLabelValues("link", tc.section, tc.result)) != 1 {
				t.Fatal("link counted under wrong label")
			}
		})
	}
}

func TestMenuNavigationDoesNotDuplicateTelegramTapsOrChangeSession(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	g := common.ChatID{Value: -1}
	chats.settings[-1] = chat.Settings{ChatID: g, Active: true, Locale: common.LocaleEN}
	chats.dmSessions[42] = -2
	user := common.UserID{Value: 42}
	m := app.NewMetrics(prometheus.NewRegistry())
	h.Metrics = m
	for _, tc := range []struct {
		role             chat.MemberRole
		callback, result string
	}{
		{chat.RoleAdministrator, "cfg:root", "ok"},
		{chat.RoleMember, "cfg:locale:EN", "denied"},
		{chat.RoleLeft, "cfg:root", "denied"},
		{chat.RoleAdministrator, "unknown", "invalid"},
	} {
		h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: tc.role})
		ctx, n := common.ObserveNavigation(t.Context())
		view, err := h.Menu(ctx, user, common.LocaleEN, common.MenuAction{Callback: chatScope(g).prefix() + tc.callback})
		if err != nil || n.Result() != tc.result || len(view.Messages) == 0 {
			t.Fatalf("expected %s menu response, got %s, error %v", tc.result, n.Result(), err)
		}
		if testutil.CollectAndCount(m.Navigation) != 0 || len(*calls) != 0 || chats.dmSessions[42] != -2 {
			t.Fatal("Mini App surfaced in Telegram")
		}
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	for _, id := range []int64{0, 42, -7, -1} {
		chats.settings[-1] = chat.Settings{ChatID: g, Active: false}
		if _, err := h.Menu(t.Context(), user, common.LocaleEN, common.MenuAction{ChatID: &id, Callback: "cfg:locale:EN"}); !errors.Is(err, chat.ErrAccessDenied) {
			t.Error("accepted unavailable or private context")
		}
	}
}

func TestManagerPickersHideFormerGroupsAndVoters(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.TeamMatchOperatorChatIDs = []int64{1}
	user := common.UserID{Value: 1}
	roles := membershipByGroup{}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	for _, g := range []chat.Settings{
		{ChatID: common.ChatID{Value: -1}, Title: "Current group", Active: true},
		{ChatID: common.ChatID{Value: -2}, Title: "Hidden group", Active: true},
		{ChatID: common.ChatID{Value: -3}, Title: "Hidden inactive"},
	} {
		chats.settings[g.ChatID.Value] = g
		chats.managed[[2]int64{g.ChatID.Value, user.Value}] = true
		roles[g.ChatID] = chat.RoleAdministrator
	}
	roles[common.ChatID{Value: -2}] = chat.RoleMember
	for _, data := range []string{"admin:open:groups", "ops:reviewers:add"} {
		*calls = nil
		if err := h.handleCallback(t.Context(), teamMatchPrivateCB(1, data)); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(*calls)
		if strings.Contains(string(raw), "Hidden") || !strings.Contains(string(raw), "Current group") {
			t.Fatal("picker used historical access")
		}
	}
	id := common.ChatID{Value: -1}
	roles[id] = chat.RoleLeft
	h.Predictions = nil
	*calls = nil
	if err := h.handleCallback(t.Context(), teamMatchPrivateCB(1, cbTeamMatchAdminPickChat(id))); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastText(*calls), ru(t, "error.forbidden")) {
		t.Fatal("no access notice after demotion")
	}
}

func TestStatsOnlyModeratorCannotChangeAppearanceOrOdds(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	id := common.ChatID{Value: -1}
	chats.settings[-1] = chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN}
	chats.moderators[[2]int64{-1, 1}] = true
	chats.permissions[[2]int64{-1, 1}] = chat.PresetStatsOnly()
	actions := []string{"cfg:pollmedia:NONE", "cfg:odds:enable:on", "cfg:odds:policy:reset"}
	for _, entry := range previewSwitches {
		actions = append(actions, entry.callback+":on", entry.callback+":off")
	}
	for _, data := range actions {
		*calls = nil
		if err := h.handleCallback(t.Context(), managementTap(bulkCallback(data, false))); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(managementNotice(t, *calls), ru(t, "error.forbidden")) {
			t.Fatal("missing permission denial")
		}
	}
	if len(chats.notifyPrefs) != 0 {
		t.Fatal("denied action changed delivery")
	}
}

func TestNavigationServiceFailureOverridesNotice(t *testing.T) {
	ctx, n := common.ObserveNavigation(t.Context())
	common.DenyNavigation(ctx)
	if navigationResult(n, errors.New("temporary failure")) != "error" {
		t.Fatal("delivery failure counted as denial")
	}
}

func TestModeratorInvitationRechecksGroupAndBothRoles(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	invs := newFakeInvitations()
	h.Invitations = invs
	group := common.ChatID{Value: -1}
	now := h.Clock.Now()
	inv := chat.ModeratorInvitation{
		ChatID: group, Token: "test", CreatedBy: common.UserID{Value: 1}, CreatedAt: now, ExpiresAt: now.Add(time.Hour), Permissions: chat.PresetStatsOnly(),
	}
	invs.items[inv.Token] = inv
	chats.settings[-1] = chat.Settings{ChatID: group, Active: true, Title: "Example group"}
	user := common.UserID{Value: 42}
	h.Authorization = chat.NewAuthorizationService(chats, perChatMembership{admins: map[int64][]common.UserID{-1: {{Value: 1}}}})
	view, err := h.Menu(t.Context(), user, common.LocaleEN, common.MenuAction{Text: "/start invite_" + inv.Token})
	if err != nil || len(view.Messages) == 0 || !strings.Contains(string(view.Messages[0]), "Example group") {
		t.Fatal("valid preview unavailable")
	}
	for _, tc := range []struct {
		name   string
		active bool
		role   chat.MemberRole
	}{
		{"no member", true, chat.RoleLeft}, {"inactive group", false, chat.RoleAdministrator}, {"inviter demoted", true, chat.RoleMember},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: tc.role})
			chats.settings[-1] = chat.Settings{ChatID: group, Active: tc.active, Title: "Example group"}
			for _, action := range []common.MenuAction{{Text: "/start invite_" + inv.Token}, {Callback: cbInvitationAccept(inv.Token)}} {
				ctx, n := common.ObserveNavigation(t.Context())
				view, err := h.Menu(ctx, user, common.LocaleEN, action)
				raw, _ := json.Marshal(view)
				if err != nil || n.Result() != "denied" || strings.Contains(string(raw), "Example group") || strings.Contains(string(raw), cbInvitationAccept(inv.Token)) {
					t.Fatal("lost access exposed a group or valid button")
				}
			}
			if invs.items[inv.Token].UsedAt != nil || len(chats.moderators) != 0 || len(*calls) != 0 {
				t.Fatal("failed check consumed a link, granted access or posted a message")
			}
		})
	}
}

func TestInaccessibleMemberListKeepsGroupActive(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	group := common.ChatID{Value: -1}
	chats.settings[-1] = chat.Settings{ChatID: group, Active: true}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{err: &APIError{ErrorCode: 400, Message: "member list is inaccessible"}})
	if _, err := h.managedGroup(t.Context(), group, common.UserID{Value: 1}); !errors.Is(err, chat.ErrAccessDenied) || !chats.settings[-1].Active {
		t.Fatal("a membership error changed group settings")
	}
}

func TestPrivateCommandDenialStaysOnTheOriginatingSurface(t *testing.T) {
	for _, viaApp := range []bool{false, true} {
		server, calls := newRecordingServer(t)
		h, chats := newTestHandler(t, server)
		t.Cleanup(server.Close)
		group := common.ChatID{Value: -31}
		user := common.UserID{Value: 42}
		chats.settings[group.Value] = chat.Settings{ChatID: group, Active: true, Locale: common.LocaleRU, Timezone: "UTC"}
		chats.dmSessions[user.Value] = group.Value
		key := [2]int64{group.Value, user.Value}
		chats.moderators[key] = true
		chats.permissions[key] = chat.PresetStatsOnly()
		text := "/timezone Europe/London"
		if viaApp {
			ctx, n := common.ObserveNavigation(t.Context())
			_, err := h.Menu(ctx, user, common.LocaleRU, common.MenuAction{ChatID: &group.Value, Text: text})
			if !errors.Is(err, chat.ErrAccessDenied) || len(*calls) != 0 || n.Result() != "denied" {
				t.Error("denied Mini App command must stay inside the app and report denied")
			}
		} else {
			msg := &Message{Chat: Chat{ID: user.Value, Type: "private"}, From: &User{ID: user.Value}, Text: &text}
			for _, role := range []chat.MemberRole{chat.RoleMember, chat.RoleLeft} {
				*calls = nil
				h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: role})
				if err := h.handlePrivateMessage(t.Context(), msg); err != nil {
					t.Error("denied DM command must not be retried")
				}
				if len(*calls) != 1 || (*calls)[0]["chat_id"] != float64(user.Value) {
					t.Error("denied DM command should notify only its author")
				}
			}
		}
		if chats.settings[group.Value].Timezone != "UTC" {
			t.Error("denied command changed group")
		}
	}
}

func TestPersonalLandingSurvivesRevocationAndTemporaryRoleFailure(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	chats.settings[-1] = chat.Settings{ChatID: common.ChatID{Value: -1}, Active: true, Locale: common.LocaleRU}
	chats.managed[[2]int64{-1, 1}] = true
	for _, membership := range []fakeMembership{{role: chat.RoleMember}, {role: chat.RoleLeft}, {err: errors.New("temporary")}} {
		*calls = nil
		h.Authorization = chat.NewAuthorizationService(chats, membership)
		if err := h.handlePrivateMessage(t.Context(), startMsg()); err != nil {
			t.Fatal(err)
		}
		keys, _ := findKeyboardButtons(*calls)
		if containsPrefix(keys, "admin:open") || !containsPrefix(keys, "d:settings") || !containsPrefix(keys, "d:profile") {
			t.Fatal("unavailable group blocked personal actions or left stale administration")
		}
	}
}

type landingRole struct {
	role  chat.MemberRole
	calls atomic.Int64
}

func (g *landingRole) Role(context.Context, common.ChatID, common.UserID) (chat.MemberRole, error) {
	g.calls.Add(1)
	return g.role, nil
}

func TestLandingSharesMembershipOnceAndRechecksNextTap(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	group := common.ChatID{Value: -31}
	chats.settings[-31] = chat.Settings{ChatID: group, Active: true, Locale: common.LocaleRU}
	chats.managed[[2]int64{-31, 1}] = true
	roles := &landingRole{}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	reader := &playerDayFake{groups: []common.ChatID{group}}
	h.Scoring = reader
	for i, role := range []chat.MemberRole{chat.RoleAdministrator, chat.RoleMember, chat.RoleLeft} {
		*calls = nil
		roles.role = role
		if err := h.handlePrivateMessage(t.Context(), startMsg()); err != nil {
			t.Fatal(err)
		}
		keys, _ := findKeyboardButtons(*calls)
		if containsPrefix(keys, "admin:open") || reader.reads != min(i+1, 2) {
			t.Fatal("stale role or day visible")
		}
		if n := roles.calls.Load(); n != int64(i+1) {
			t.Errorf("role checks = %d, want %d", n, i+1)
		}
	}
	roles.role = chat.RoleAdministrator
	if err := h.handleCallback(t.Context(), teamMatchPrivateCB(1, "d:home")); err != nil {
		t.Fatal(err)
	}
	if roles.calls.Load() != 4 || reader.reads != 3 {
		t.Fatal("personal button did not check a fresh role once")
	}
}

func TestRetiredMenusOnlyAnswerWithRestart(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := chat.Settings{ChatID: common.ChatID{Value: -55}, Locale: common.LocaleRU, Active: true}
	chats.settings[-55] = s
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	for _, old := range []string{"bulk:menu", "idea:menu", "idea:write", "settings:root", "events:cleanup", "team_matches:list:0", "tmatch_admin:add", "miniapp:request", "miniapp:pending", "noop"} {
		for _, surface := range []string{"private", "managed", "group"} {
			*calls = nil
			cb := notifyCallback(old)
			switch surface {
			case "group":
				cb.Message.Chat = Chat{ID: -55, Type: "supergroup"}
			case "managed":
				cb = notifyCallback(chatScope(s.ChatID).prefix() + old)
			}
			if err := h.handleCallback(t.Context(), cb); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 || (*calls)[0]["__method"] != "answerCallbackQuery" || recordedText((*calls)[0]) != ru(t, "dashboard.expired") {
				t.Fatalf("obsolete %s action %s did not lead to /menu", surface, old)
			}
		}
	}
}
