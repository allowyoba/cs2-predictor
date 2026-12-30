package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func approvalCallback(user int64) *CallbackQuery {
	return &CallbackQuery{ID: "test", From: User{ID: user}, Message: &Message{Chat: Chat{ID: user, Type: "private"}, MessageID: 1}}
}

func TestModeratorActionPermissions(t *testing.T) {
	ctx := context.Background()
	group, event := common.ChatID{Value: -1}, common.NewEventID()
	h, chats, pending, _ := setupUnsubscribeTest(t, nil, nil, event, group)
	h.Targets = &fakeTargets{}
	actor := common.UserID{Value: 1}
	cb := approvalCallback(actor.Value)
	settings := chats.settings[group.Value]
	for _, test := range []struct {
		permitted chat.Permission
		actions   []string
	}{
		{chat.PermissionManageEvents, []string{
			cbSubscribe(event), cbUnsubscribe(event), cbEventTopic(event), crossSellDismissPrefix + compactUUID(event.Value),
			"tour:cleanup:0:ok123456789abc", (majorAction{event, 0, "on"}).route("p"), (majorAction{event, 0, "1"}).route("a"),
		}},
		{chat.PermissionManageMatches, []string{
			"fl:v:T:" + compactUUID(event.Value), "fl:i:T:" + compactUUID(event.Value),
			"fl:v:P:" + compactUUID(event.Value), "fl:i:P:" + compactUUID(event.Value), "fl:m:T:" + compactUUID(event.Value),
			"fl:+:T:" + compactUUID(event.Value), "fl:-:T:" + compactUUID(event.Value), "fl:o:T:" + compactUUID(event.Value),
		}},
	} {
		for _, permission := range chat.AllPermissions() {
			if permission == test.permitted {
				continue
			}
			if err := chats.AddModerator(ctx, chat.Moderator{ChatID: group, UserID: actor, Permissions: []chat.Permission{permission}}); err != nil {
				t.Fatal(err)
			}
			for _, data := range test.actions {
				if _, err := h.routeCallback(ctx, cb, settings, data); !errors.Is(err, chat.ErrAccessDenied) {
					t.Errorf("%s was not denied an action requiring %s (%T)", permission, test.permitted, err)
				}
			}
		}
	}
	if len(pending.items) > 0 || len(h.Targets.(*fakeTargets).subs) > 0 {
		t.Fatal("denied actions still wrote subscriptions or approvals")
	}
}

func TestModeratorTopicPermissions(t *testing.T) {
	ctx := context.Background()
	group, event := common.ChatID{Value: -1}, common.NewEventID()
	h, chats, _, _ := setupUnsubscribeTest(t, nil, nil, event, group)
	actor := common.UserID{Value: 1}
	topic := int64(93)
	msg := &Message{From: &User{ID: actor.Value}, Chat: Chat{ID: group.Value, Type: "supergroup"}, MessageThreadID: &topic}
	action := common.MenuAction{ChatID: &group.Value, TopicID: &topic, EventID: event.Value.String()}
	for _, permission := range chat.AllPermissions() {
		if err := chats.AddModerator(ctx, chat.Moderator{ChatID: group, UserID: actor, Permissions: []chat.Permission{permission}}); err != nil {
			t.Fatal(err)
		}
		err := h.setTopic(ctx, msg, chats.settings[group.Value])
		if permission == chat.PermissionManageGroupSettings {
			if err != nil {
				t.Fatal(err)
			}
		} else if !errors.Is(err, chat.ErrAccessDenied) {
			t.Errorf("%s changed the default topic", permission)
		}
		_, err = h.Menu(ctx, actor, common.LocaleRU, action)
		if permission == chat.PermissionManageEvents {
			if err != nil {
				t.Fatal(err)
			}
		} else if !errors.Is(err, chat.ErrAccessDenied) {
			t.Errorf("%s changed the tournament topic", permission)
		}
	}
}

func TestApprovalRecipientsHaveActionPermission(t *testing.T) {
	ctx := context.Background()
	group, event := common.ChatID{Value: -1}, common.NewEventID()
	for _, kind := range []chat.ApprovalKind{chat.ApprovalUnsubscribe, chat.ApprovalDisableGame} {
		actor := common.UserID{Value: 1}
		h, chats, _, _ := setupUnsubscribeTest(t, []common.UserID{actor}, nil, event, group)
		for i, grant := range []chat.Permission{chat.PermissionViewStats, chat.PermissionManageEvents, chat.PermissionManageGroupSettings, chat.PermissionManageMatches} {
			user := common.UserID{Value: int64(i + 2)}
			if err := chats.AddModerator(ctx, chat.Moderator{ChatID: group, UserID: user, Permissions: []chat.Permission{grant}}); err != nil {
				t.Fatal(err)
			}
			if err := chats.SetDMReachable(ctx, user, true); err != nil {
				t.Fatal(err)
			}
		}
		wantID := int64(3)
		data := cbUnsubscribe(event)
		if kind == chat.ApprovalDisableGame {
			wantID = 4
			data = "cfg:games:off:" + string(competition.GameCS2)
			if err := chats.SetEnabledGames(ctx, group, []competition.GameCode{competition.GameCS2}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.routeCallback(ctx, approvalCallback(1), chats.settings[group.Value], data); err != nil {
			t.Fatal(err)
		}
		queued := h.Outbox.(*fakeOutbox).enqueued
		if len(queued) != 1 || queued[0].UserID != wantID {
			t.Errorf("%s queued %d messages, expected one eligible moderator", kind, len(queued))
		}
	}
}

func TestApprovalRechecksBothSigners(t *testing.T) {
	ctx := context.Background()
	group, event := common.ChatID{Value: -1}, common.NewEventID()
	for _, kind := range []chat.ApprovalKind{chat.ApprovalUnsubscribe, chat.ApprovalDisableGame} {
		for _, removed := range []int64{1, 2} {
			h, chats, pending, _ := setupUnsubscribeTest(t, nil, nil, event, group)
			if err := chats.SetEnabledGames(ctx, group, []competition.GameCode{competition.GameCS2}); err != nil {
				t.Fatal(err)
			}
			for _, user := range []int64{1, 2} {
				grants := chat.PresetFullAccess()
				if user == removed {
					grants = chat.PresetStatsOnly()
				}
				if err := chats.AddModerator(ctx, chat.Moderator{ChatID: group, UserID: common.UserID{Value: user}, Permissions: grants}); err != nil {
					t.Fatal(err)
				}
			}
			p := chat.PendingApproval{ID: common.NewRequestID(), ChatID: group, Kind: kind, RequestedBy: common.UserID{Value: 1}, ExpiresAt: h.Clock.Now().Add(time.Hour)}
			if kind == chat.ApprovalUnsubscribe {
				p.EventID = &event
			} else {
				p.Subject = string(competition.GameCS2)
			}
			if err := pending.Create(ctx, p); err != nil {
				t.Fatal(err)
			}
			if removed == 2 {
				if _, err := h.rejectUnsubscribe(ctx, approvalCallback(2), p.ID.String()); !errors.Is(err, chat.ErrAccessDenied) {
					t.Errorf("unauthorized rejection of %s", kind)
				}
			}
			if _, err := h.confirmUnsubscribe(ctx, approvalCallback(2), p.ID.String()); !errors.Is(err, chat.ErrAccessDenied) {
				t.Errorf("unauthorized confirmation of %s", kind)
			}
			if len(pending.items) != 1 || len(h.Subscriptions.(*dataSubs).unsubscribed) > 0 || !chats.settings[group.Value].GameEnabled(competition.GameCS2) {
				t.Errorf("request changed after loss of permissions for %s", kind)
			}
		}
	}
}

type failedDecision struct{ *fakePendingApprovals }

var errDecisionFailed = errors.New("decision failed")

func (failedDecision) Resolve(context.Context, common.RequestID, time.Time) (bool, error) {
	return false, errDecisionFailed
}

func TestFailedDecisionDoesNotChangeGroupOrNotify(t *testing.T) {
	ctx := context.Background()
	group, event := common.ChatID{Value: -1}, common.NewEventID()
	for _, kind := range []chat.ApprovalKind{chat.ApprovalUnsubscribe, chat.ApprovalDisableGame} {
		for _, approve := range []bool{false, true} {
			user := common.UserID{Value: 1}
			h, chats, pending, calls := setupUnsubscribeTest(t, []common.UserID{user}, nil, event, group)
			if err := chats.SetEnabledGames(ctx, group, []competition.GameCode{competition.GameCS2}); err != nil {
				t.Fatal(err)
			}
			h.PendingApprovals = failedDecision{pending}
			p := chat.PendingApproval{ID: common.NewRequestID(), ChatID: group, Kind: kind, RequestedBy: user, ExpiresAt: h.Clock.Now().Add(time.Hour), SelfConfirmable: true}
			if kind == chat.ApprovalUnsubscribe {
				p.EventID = &event
			} else {
				p.Subject = string(competition.GameCS2)
			}
			if err := pending.Create(ctx, p); err != nil {
				t.Fatal(err)
			}
			decide := h.rejectUnsubscribe
			if approve {
				decide = h.confirmUnsubscribe
			}
			_, err := decide(ctx, approvalCallback(user.Value), p.ID.String())
			if !errors.Is(err, errDecisionFailed) || len(*calls) > 0 || len(pending.items) != 1 || len(h.Subscriptions.(*dataSubs).unsubscribed) > 0 || !chats.settings[group.Value].GameEnabled(competition.GameCS2) {
				t.Errorf("error resolving %s (approve=%t) was not safe", kind, approve)
			}
		}
	}
}

func findMenuButton(t *testing.T, view common.MenuView, prefix string) string {
	t.Helper()
	for _, raw := range view.Messages {
		var msg struct {
			Keyboard InlineKeyboard `json:"reply_markup"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		for _, row := range msg.Keyboard.InlineKeyboard {
			for _, button := range row {
				if button.CallbackData == nil {
					continue
				}
				_, data := splitCallbackScope(*button.CallbackData)
				if strings.HasPrefix(data, prefix) {
					return *button.CallbackData
				}
			}
		}
	}
	return ""
}

func TestDisableFromMiniAppIsBoundToOneGroupAndOneRequest(t *testing.T) {
	ctx := context.Background()
	id, actor := common.ChatID{Value: -1}, common.UserID{Value: 1}
	h, chats, pending, calls := setupUnsubscribeTest(t, []common.UserID{actor, {Value: 2}}, nil, common.NewEventID(), id)
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2, competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	view, err := h.Menu(ctx, actor, common.LocaleEN, common.MenuAction{ChatID: &id.Value, Callback: "cfg:games:review:DOTA2"})
	if err != nil {
		t.Fatal(err)
	}
	action := findMenuButton(t, view, "cfg:games:off:")
	if action != chatScope(id).prefix()+"cfg:games:off:DOTA2" || len(pending.items) > 0 || len(*calls) > 0 {
		t.Fatal("preview was not a scoped, read-only action")
	}
	var requestID common.RequestID
	for range 2 {
		view, err = h.Menu(ctx, actor, common.LocaleEN, common.MenuAction{Callback: action})
		if err != nil {
			t.Fatal(err)
		}
		if len(pending.items) != 1 || len(h.Outbox.(*fakeOutbox).enqueued) != 1 || len(*calls) != 0 {
			t.Fatal("replaying a tap must reuse one request")
		}
		for _, p := range pending.items {
			requestID = p.ID
		}
		if findMenuButton(t, view, "unsubok:") != "" || findMenuButton(t, view, "unsubreject:") != chatScope(id).prefix()+"unsubreject:"+requestID.String() {
			t.Fatal("requester's screen must only offer withdrawal")
		}
	}
	if !chats.settings[id.Value].GameEnabled(competition.GameDota2) {
		t.Fatal("disabled before a second signature")
	}
	if _, err = h.confirmUnsubscribe(ctx, approvalCallback(2), requestID.String()); err != nil {
		t.Fatal(err)
	}
	if chats.settings[id.Value].GameEnabled(competition.GameDota2) || !chats.settings[id.Value].GameEnabled(competition.GameCS2) {
		t.Fatal("wrong game change")
	}
	if _, err = h.Menu(ctx, actor, common.LocaleEN, common.MenuAction{Callback: action}); err != nil {
		t.Fatal(err)
	}
	if chats.settings[id.Value].GameEnabled(competition.GameDota2) || len(pending.items) > 0 {
		t.Fatal("stale disable action reversed the result")
	}
}

func TestStaleApprovalAndWrongGroupAreIgnored(t *testing.T) {
	ctx := context.Background()
	id, event, actor := common.ChatID{Value: -1}, common.NewEventID(), common.UserID{Value: 1}
	h, chats, pending, calls := setupUnsubscribeTest(t, []common.UserID{actor}, nil, event, id)
	p := chat.PendingApproval{ID: common.NewRequestID(), Kind: chat.ApprovalUnsubscribe, ChatID: id, EventID: &event, RequestedBy: actor, SelfConfirmable: true, ExpiresAt: h.Clock.Now().Add(time.Hour)}
	if err := pending.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	cb := approvalCallback(1)
	for _, decide := range []func(context.Context, *CallbackQuery, string) (bool, error){h.confirmUnsubscribe, h.rejectUnsubscribe} {
		if _, err := decide(withCallbackScope(ctx, chatScope(common.ChatID{Value: -2})), cb, p.ID.String()); !errors.Is(err, chat.ErrAccessDenied) {
			t.Fatal("accepted a different group stamp")
		}
		cb.Message.Chat = Chat{ID: -2, Type: "group"}
		if _, err := decide(ctx, cb, p.ID.String()); !errors.Is(err, chat.ErrAccessDenied) {
			t.Fatal("accepted a different origin group")
		}
		cb = approvalCallback(1)
	}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Active: false}
	if _, err := h.confirmUnsubscribe(ctx, cb, p.ID.String()); err != nil {
		t.Fatal(err)
	}
	if len(pending.items) != 1 || len(h.Subscriptions.(*dataSubs).unsubscribed) > 0 {
		t.Fatal("inactive chat changed")
	}
	for _, c := range *calls {
		if c["__method"] != "answerCallbackQuery" {
			t.Fatal("stale request exposed details")
		}
	}
}

func TestConfirmationPublisherSkipsStaleDeliveries(t *testing.T) {
	ctx := context.Background()
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	pub, id := testConfirmationPublisher(t, server, chats, h.Texts)
	pending := pub.Approvals.(*fakePendingApprovals)
	p := pending.items[id.String()]
	payload, err := json.Marshal(common.UnsubscribeConfirmationNotification{UserID: 2, RequestID: id.String()})
	if err != nil {
		t.Fatal(err)
	}
	message := common.OutboxMessage{AggregateID: p.ChatID.String(), Payload: string(payload)}
	discard := func() {
		t.Helper()
		var discarded *common.DiscardedError
		if err := pub.Publish(ctx, message); !errors.As(err, &discarded) || len(*calls) != 0 {
			t.Fatalf("expected discarded delivery, got %T", err)
		}
	}
	message.AggregateID = "-2"
	discard()
	message.AggregateID = p.ChatID.String()
	pub.Authorization = chat.NewAuthorizationService(chats, &fakeAdminMembership{admins: []common.UserID{{Value: 1}}})
	if err := chats.AddModerator(ctx, chat.Moderator{ChatID: p.ChatID, UserID: common.UserID{Value: 2}, Permissions: chat.PresetStatsOnly()}); err != nil {
		t.Fatal(err)
	}
	discard()
	pub.Authorization = chat.NewAuthorizationService(chats, &fakeAdminMembership{admins: []common.UserID{{Value: 2}}})
	discard()
	pub.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	pub.Clock = common.FixedClock(p.ExpiresAt)
	discard()
	pub.Clock = common.SystemUTCClock()
	subs := pub.Subscriptions.(*dataSubs)
	subs.subs[0].SubscribedAt = p.CreatedAt.Add(time.Minute)
	discard()
	subs.subs[0].SubscribedAt = p.CreatedAt
	delete(pending.items, id.String())
	discard()
}

func TestPrivateManagerMenuOnlyShowsGrantedActions(t *testing.T) {
	ctx := context.Background()
	id, actor, event := common.ChatID{Value: -1}, common.UserID{Value: 2}, common.NewEventID()
	h, chats, _, _ := setupUnsubscribeTest(t, nil, nil, event, id)
	for _, grant := range chat.AllPermissions() {
		if err := chats.AddModerator(ctx, chat.Moderator{ChatID: id, UserID: actor, Permissions: []chat.Permission{grant}}); err != nil {
			t.Fatal(err)
		}
		check := func(action string, limits map[string]bool) {
			t.Helper()
			view, err := h.Menu(ctx, actor, common.LocaleEN, common.MenuAction{ChatID: &id.Value, Callback: action})
			if err != nil {
				t.Fatal(err)
			}
			for prefix, expected := range limits {
				if (findMenuButton(t, view, prefix) != "") != expected {
					t.Errorf("panel %s, grant %s: expected %s visible=%t", action, grant, prefix, expected)
				}
			}
		}
		manage := grant == chat.PermissionManageGroupSettings
		events := grant == chat.PermissionManageEvents
		matches := grant == chat.PermissionManageMatches
		check("cfg:root", map[string]bool{"cfg:section:tournaments": manage || events || matches, "cfg:games": manage, "cfg:section:surveys": manage, "cfg:section:access": true})
		if manage || events || matches {
			check("cfg:section:tournaments", map[string]bool{"admin:targets": matches, "admin:events": events, "cfg:games": manage})
		}
		if manage {
			check("cfg:section:results", map[string]bool{"copy:menu": true})
			check("cfg:section:surveys", map[string]bool{"ask:pick:": false, "cfg:survey": true})
		}
		check("cfg:section:access", map[string]bool{"cfg:history": grant == chat.PermissionViewStats, "cfg:moderators": true})
		check("cfg:moderators", map[string]bool{"access:add": false, "access:card:": false})
		check("admin:events", map[string]bool{"tour:add": events, "tour:list": true})
		check(cbEventView(event), map[string]bool{"unsubscribe:": events, "event-topic:": events, "rank:p:": true})
	}
}

func TestStaleSubscriptionAndNewApproverNeedFreshConsent(t *testing.T) {
	ctx := t.Context()
	group, event, actor := common.ChatID{Value: -1}, common.NewEventID(), common.UserID{Value: 1}
	h, chats, pending, calls := setupUnsubscribeTest(t, []common.UserID{actor}, nil, event, group)
	token := common.NewRequestID()
	proposal := chat.PendingApproval{ID: token, ChatID: group, EventID: &event, Kind: chat.ApprovalUnsubscribe, RequestedBy: actor, SelfConfirmable: true, CreatedAt: h.Clock.Now(), ExpiresAt: h.Clock.Now().Add(time.Hour)}
	if err := pending.Create(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	eligible := common.UserID{Value: 2}
	if err := chats.AddModerator(ctx, chat.Moderator{ChatID: group, UserID: eligible, Permissions: chat.PresetContent()}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetDMReachable(ctx, eligible, true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.confirmUnsubscribe(ctx, approvalCallback(1), token.String()); err != nil {
		t.Fatal(err)
	}
	if len(pending.items) != 1 {
		t.Fatal("self approval accepted despite a reachable second manager")
	}
	subs := h.Subscriptions.(*dataSubs)
	subs.subs = []subscription.EventSubscription{{ChatID: group, EventID: event, SubscribedAt: proposal.CreatedAt.Add(time.Minute), Active: true}}
	if _, err := h.confirmUnsubscribe(ctx, approvalCallback(2), token.String()); err != nil {
		t.Fatal(err)
	}
	if len(subs.unsubscribed) > 0 {
		t.Fatal("old approval removed the new subscription")
	}
	for _, call := range *calls {
		if call["__method"] != "answerCallbackQuery" {
			t.Fatal("unexpected change announcement")
		}
	}
}

func TestModeratorMatchPermissionAndTopicBinding(t *testing.T) {
	ctx := t.Context()
	group, event, actor := common.ChatID{Value: -1}, common.NewEventID(), common.UserID{Value: 1}
	h, chats, _, _ := setupUnsubscribeTest(t, nil, nil, event, group)
	if err := chats.AddModerator(ctx, chat.Moderator{ChatID: group, UserID: actor, Permissions: chat.PresetContent()}); err != nil {
		t.Fatal(err)
	}
	h.Targets = &fakeTargets{}
	team := common.NewTeamID()
	h.Catalog = &dataCatalog{teams: []competition.Team{{ID: team, Name: "Alpha"}}, events: map[common.EventID]competition.Event{event: {ID: event}}}
	if _, err := h.routeCallback(ctx, approvalCallback(1), chats.settings[group.Value], "fl:+:T:"+compactUUID(team.Value)); err != nil {
		t.Fatal(err)
	}
	if list := h.Targets.(*fakeTargets).subs; len(list) != 1 || list[0].ChatID != group || !list[0].Active {
		t.Fatal("authorized match subscription not saved")
	}
	topic := int64(100)
	action := common.MenuAction{ChatID: &group.Value, TopicID: &topic, EventID: common.NewEventID().Value.String()}
	if _, err := h.Menu(ctx, actor, common.LocaleEN, action); !errors.Is(err, common.ErrInvalidMenuAction) {
		t.Fatal("bound a missing event")
	}
	action.EventID = event.Value.String()
	h.Subscriptions = &dataSubs{}
	if _, err := h.Menu(ctx, actor, common.LocaleEN, action); !errors.Is(err, common.ErrInvalidMenuAction) {
		t.Fatal("bound an unrelated event")
	}
	delete(chats.settings, group.Value)
	if _, err := h.Menu(ctx, actor, common.LocaleEN, action); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("bound a missing group")
	}
}

func TestNewSubscriptionRequiresNewApprovalRequest(t *testing.T) {
	ctx := t.Context()
	group, event, user := common.ChatID{Value: -1}, common.NewEventID(), common.UserID{Value: 1}
	h, _, pending, _ := setupUnsubscribeTest(t, []common.UserID{user}, nil, event, group)
	proposal := chat.PendingApproval{Kind: chat.ApprovalUnsubscribe, ChatID: group, EventID: &event, RequestedBy: user}
	first, _, err := h.requestApproval(ctx, proposal, "Event", "Fixture")
	if err != nil {
		t.Fatal(err)
	}
	h.Subscriptions.(*dataSubs).subs[0].SubscribedAt = first.CreatedAt.Add(time.Minute)
	h.Clock = common.FixedClock(first.CreatedAt.Add(2 * time.Minute))
	next, _, err := h.requestApproval(ctx, proposal, "Event", "Fixture")
	if err != nil || next.ID == first.ID || len(pending.items) != 1 || !next.ExpiresAt.After(first.ExpiresAt) {
		t.Fatal("renewing a subscription reused the old request")
	}
	if stale, err := pending.Find(ctx, first.ID); err != nil || stale != nil {
		t.Fatal("old request remains usable")
	}
}
