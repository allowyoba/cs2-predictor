package telegram

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// findKeyboardButtons walks every recorded API call's reply_markup and
// returns the set of callback_data/url values seen — used to assert which
// buttons a screen offered.
func findKeyboardButtons(calls []map[string]any) (callbackData, urls []string) {
	for _, c := range calls {
		kb, ok := c["reply_markup"].(map[string]any)
		if !ok {
			continue
		}
		rows, _ := kb["inline_keyboard"].([]any)
		for _, row := range rows {
			for _, btn := range row.([]any) {
				b := btn.(map[string]any)
				if cd, ok := b["callback_data"].(string); ok {
					// Assert on the action, not the scope envelope the send
					// boundary wraps it in (see callbackdata.go) — a test
					// about which buttons a screen offers shouldn't care
					// whether that screen happens to be owner- or chat-bound.
					_, payload := splitCallbackScope(cd)
					callbackData = append(callbackData, payload)
				}
				if u, ok := b["url"].(string); ok {
					urls = append(urls, u)
				}
			}
		}
	}
	return callbackData, urls
}

func containsPrefix(values []string, prefix string) bool {
	for _, v := range values {
		if strings.HasPrefix(v, prefix) {
			return true
		}
	}
	return false
}

// --- subscribedEvents dmContext behavior ---

func TestSubscribedEvents_GroupContextDefersActionsUntilTournamentIsSelected(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	eventID := common.NewEventID()
	catalog := &dataCatalog{events: map[common.EventID]competition.Event{eventID: {ID: eventID, Name: "Major", Game: competition.GameCS2}}}
	handler.Catalog = catalog
	handler.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{ChatID: common.ChatID{Value: -1}, EventID: eventID}}}
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU}

	topicID := int64(555)
	target := replyTarget{chatID: settings.ChatID, topicID: &topicID}
	if err := handler.subscribedEvents(context.Background(), target, settings, false); err != nil {
		t.Fatal(err)
	}

	cds, _ := findKeyboardButtons(*calls)
	if containsPrefix(cds, "unsubscribe:") {
		t.Fatalf("group context must not offer Unsubscribe, got buttons %v", cds)
	}
	if containsPrefix(cds, "event-topic:") {
		t.Fatalf("subscription list should not render per-tournament actions inline, got buttons %v", cds)
	}
	if !containsPrefix(cds, "tour:v:") {
		t.Fatalf("subscription list must offer a tournament detail entry, got buttons %v", cds)
	}

	*calls = nil
	if err := handler.eventDetails(context.Background(), target, settings, eventID, false); err != nil {
		t.Fatal(err)
	}
	cds, _ = findKeyboardButtons(*calls)
	if !containsPrefix(cds, "event-topic:") {
		t.Fatalf("group tournament detail inside a topic should offer Bind topic, got buttons %v", cds)
	}
}

func TestSubscribedEvents_DMContextDefersUnsubscribeUntilTournamentIsSelected(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	if err := chats.AddModerator(t.Context(), chat.Moderator{ChatID: common.ChatID{Value: -1}, UserID: common.UserID{Value: 42}, Permissions: []chat.Permission{chat.PermissionManageEvents}}); err != nil {
		t.Fatal(err)
	}
	eventID := common.NewEventID()
	catalog := &dataCatalog{events: map[common.EventID]competition.Event{eventID: {ID: eventID, Name: "Major", Game: competition.GameCS2}}}
	handler.Catalog = catalog
	handler.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{ChatID: common.ChatID{Value: -1}, EventID: eventID}}}
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU}

	// A DM target never carries a topicID at all — private chats have none.
	target := sendTarget(common.ChatID{Value: 42}, nil)
	if err := handler.subscribedEvents(context.Background(), target, settings, true); err != nil {
		t.Fatal(err)
	}

	cds, _ := findKeyboardButtons(*calls)
	if containsPrefix(cds, "unsubscribe:") {
		t.Fatalf("subscription list should not render destructive actions inline, got buttons %v", cds)
	}
	if containsPrefix(cds, "event-topic:") {
		t.Fatalf("DM context must never offer Bind topic (no topic concept in a DM), got buttons %v", cds)
	}
	if !containsPrefix(cds, "tour:m:") {
		t.Fatalf("subscription list must offer a tournament detail entry, got buttons %v", cds)
	}

	*calls = nil
	if err := handler.eventDetails(context.Background(), target, settings, eventID, true); err != nil {
		t.Fatal(err)
	}
	cds, _ = findKeyboardButtons(*calls)
	if !containsPrefix(cds, "unsubscribe:") {
		t.Fatalf("DM tournament detail should offer Unsubscribe, got buttons %v", cds)
	}
}

// --- group command redirects ---

func TestGroupEventsCommand_RedirectsToDMWhenBotUsernameSet(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.BotUsername = "cs2predictor_bot"
	handler.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})

	msg := &Message{Chat: Chat{ID: -1, Type: "group"}, From: &User{ID: 1}, Text: strPtr("/events FISSURE")}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	_, urls := findKeyboardButtons(*calls)
	if !containsPrefix(urls, "https://t.me/cs2predictor_bot?start=admin_") {
		t.Fatalf("expected a DM deep-link redirect, got urls %v", urls)
	}
	for _, c := range *calls {
		if text, ok := c["text"].(string); ok && strings.Contains(text, "FISSURE") {
			t.Fatalf("expected no in-group search results, got a message referencing the query: %q", text)
		}
	}
}

func TestGroupEventsCommand_FallsBackToDirectSearchWhenBotUsernameEmpty(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server) // BotUsername left empty
	handler.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})

	msg := &Message{Chat: Chat{ID: -1, Type: "group"}, From: &User{ID: 1}, Text: strPtr("/events top")}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	// No BotUsername => falls back to the old direct behavior: renderEventBrowse
	// runs (fakeCatalog returns no events, but the browse screen itself must
	// still render into the group, not bounce to a DM redirect).
	_, urls := findKeyboardButtons(*calls)
	if containsPrefix(urls, "https://t.me/") {
		t.Fatalf("expected no DM redirect when BotUsername is unresolved, got urls %v", urls)
	}
}

func TestGroupTimezoneCommand_RedirectsToDMWhenBotUsernameSet(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.BotUsername = "cs2predictor_bot"
	handler.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	groupChatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: groupChatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})

	msg := &Message{Chat: Chat{ID: -1, Type: "group"}, From: &User{ID: 1}, Text: strPtr("/timezone Europe/London")}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	saved, err := chats.Find(context.Background(), groupChatID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Timezone == "Europe/London" {
		t.Fatal("expected the group timezone command to be redirected to DM, not applied directly")
	}
	_, urls := findKeyboardButtons(*calls)
	if !containsPrefix(urls, "https://t.me/cs2predictor_bot?start=admin_") {
		t.Fatalf("expected a DM deep-link redirect, got urls %v", urls)
	}
}

func TestGroupTimezoneCommand_FallsBackToDirectChangeWhenBotUsernameEmpty(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server) // BotUsername left empty
	handler.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	groupChatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: groupChatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})

	msg := &Message{Chat: Chat{ID: -1, Type: "group"}, From: &User{ID: 1}, Text: strPtr("/timezone Europe/London")}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	saved, err := chats.Find(context.Background(), groupChatID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Timezone != "Europe/London" {
		t.Fatalf("expected the direct timezone change to still work when BotUsername is unresolved, got %q", saved.Timezone)
	}
}

func TestTopicsCommand_RendersTournamentPickerBeforeBindAction(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	eventID := common.NewEventID()
	handler.Catalog = &dataCatalog{events: map[common.EventID]competition.Event{eventID: {ID: eventID, Name: "Major", Game: competition.GameCS2}}}
	handler.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{ChatID: common.ChatID{Value: -1}, EventID: eventID}}}

	msg := &Message{Chat: Chat{ID: -1, Type: "group"}, From: &User{ID: 1}, Text: strPtr("/topics"), MessageThreadID: int64Ptr(555)}
	if err := handler.handleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	cds, _ := findKeyboardButtons(*calls)
	if containsPrefix(cds, "unsubscribe:") {
		t.Fatalf("/topics must never offer Unsubscribe, got %v", cds)
	}
	if containsPrefix(cds, "event-topic:") {
		t.Fatalf("/topics should keep the first screen selection-only, got %v", cds)
	}
	if !containsPrefix(cds, "tour:v:") {
		t.Fatalf("/topics should offer tournament selection, got %v", cds)
	}
}

func int64Ptr(n int64) *int64 { return &n }

// --- DM-side command handling ---

func TestPrivateMessage_TimezoneCommandAppliesToManagedChatAndRepliesInDM(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	groupChatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: groupChatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	userID := common.UserID{Value: 42}
	_ = chats.SetDMSession(context.Background(), userID, groupChatID)

	msg := &Message{Chat: Chat{ID: 42, Type: "private"}, From: &User{ID: 42}, Text: strPtr("/timezone Europe/London")}
	if err := handler.handlePrivateMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	saved, err := chats.Find(context.Background(), groupChatID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Timezone != "Europe/London" {
		t.Fatalf("group chat timezone = %q, want Europe/London (the DM command should apply to the managed chat)", saved.Timezone)
	}
	targetedGroupChat := false
	for _, c := range *calls {
		if chatID, ok := c["chat_id"].(float64); ok && int64(chatID) == groupChatID.Value {
			targetedGroupChat = true
		}
	}
	if targetedGroupChat {
		t.Fatal("the confirmation must be sent to the DM, not posted into the group chat")
	}
}

func TestPrivateMessage_EventsCommandRepliesIntoDMNotManagedChat(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	groupChatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: groupChatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	userID := common.UserID{Value: 42}
	_ = chats.SetDMSession(context.Background(), userID, groupChatID)

	msg := &Message{Chat: Chat{ID: 42, Type: "private"}, From: &User{ID: 42}, Text: strPtr("/events top")}
	if err := handler.handlePrivateMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	targetedGroupChat := false
	targetedDM := false
	for _, c := range *calls {
		chatID, ok := c["chat_id"].(float64)
		if !ok {
			continue
		}
		if int64(chatID) == groupChatID.Value {
			targetedGroupChat = true
		}
		if int64(chatID) == 42 {
			targetedDM = true
		}
	}
	if targetedGroupChat {
		t.Fatal("the search/browse screen must not be posted into the managed group chat")
	}
	if !targetedDM {
		t.Fatal("the search/browse screen must be posted into the DM")
	}
}

func TestPrivateMessage_SearchReplyUsesPromptAfterGroupSwitch(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	groupChatID := common.ChatID{Value: -1}
	_, _ = chats.Save(context.Background(), chat.Settings{EnabledGames: []competition.GameCode{competition.GameCS2}, ChatID: groupChatID, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})
	userID := common.UserID{Value: 42}
	handler.BotID = 1234
	other := common.ChatID{Value: -2}
	_, _ = chats.Save(t.Context(), chat.Settings{EnabledGames: []competition.GameCode{competition.GameCS2}, ChatID: other, Locale: common.LocaleRU, Active: true})
	_ = chats.SetDMSession(t.Context(), userID, other)

	promptText := stripHTML(handler.Texts.Get("events.search_prompt", common.LocaleRU)) + "\nTest User"
	reply := &Message{Chat: Chat{ID: 42, Type: "private"}, MessageID: 100, Text: strPtr(promptText), From: &User{ID: handler.BotID}, ReplyMarkup: &InlineKeyboard{InlineKeyboard: [][]InlineButton{{button("Back", chatScope(groupChatID).prefix()+"admin:events")}}}}
	msg := &Message{Chat: Chat{ID: 42, Type: "private"}, From: &User{ID: 42}, Text: strPtr("FISSURE"), ReplyToMessage: reply}
	if err := handler.handlePrivateMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	found := false
	for _, c := range *calls {
		if chatID, ok := c["chat_id"].(float64); ok && int64(chatID) == 42 {
			if text, ok := c["text"].(string); ok && strings.Contains(text, "FISSURE") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("expected the search-by-reply flow to run against the managed chat and reply in the DM")
	}
	keys, _ := json.Marshal(lastKeyboardCall(t, *calls)["reply_markup"])
	if !strings.Contains(string(keys), chatScope(groupChatID).prefix()+"tour:add") {
		t.Error("event search lost its group context")
	}
}

func TestPrivateMessage_NoDMSessionEventsCommandFallsBackToPersonalStats(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)

	msg := &Message{Chat: Chat{ID: 42, Type: "private"}, From: &User{ID: 42}, Text: strPtr("/events top")}
	if err := handler.handlePrivateMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	found := false
	for _, c := range *calls {
		if text, ok := c["text"].(string); ok && strings.Contains(text, ru(t, "private.cabinet_choose")) {
			found = true
		}
	}
	if !found {
		t.Fatal("with no active DM session, /events should fall back to the personal-stats screen")
	}
}

func TestSearchPromptsCarryOriginalGroupAndRejectInvalidReplies(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.BotID = 101
	actor := common.UserID{Value: 42}
	a, b := common.ChatID{Value: -10}, common.ChatID{Value: -11}
	roles := membershipByGroup{a: chat.RoleAdministrator, b: chat.RoleAdministrator}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	for _, id := range []common.ChatID{a, b} {
		_, err := chats.Save(t.Context(), chat.Settings{ChatID: id, Title: "A & B", Active: true, Locale: common.LocaleEN, EnabledGames: []competition.GameCode{competition.GameCS2}})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct{ entry, back string }{{"tour:search:c", "admin:events"}, {"fl:search", "admin:targets"}, {"fl:psearch", "admin:targets"}} {
		view, err := h.Menu(t.Context(), actor, common.LocaleEN, common.MenuAction{ChatID: &a.Value, Callback: test.entry})
		if err != nil || len(view.Messages) == 0 {
			t.Fatal("missing prompt", test.entry, err)
		}
		var sent struct {
			Text   string         `json:"text"`
			Back   string         `json:"back_callback"`
			Markup InlineKeyboard `json:"reply_markup"`
		}
		for _, m := range view.Messages {
			if err = json.Unmarshal(m, &sent); err != nil {
				t.Fatal(err)
			}
			if sent.Markup.ForceReply {
				break
			}
		}
		if !sent.Markup.ForceReply || sent.Back != chatScope(a).prefix()+test.back || !strings.Contains(sent.Text, "A &amp; B") {
			t.Fatal("unbound prompt", test.entry)
		}
		prompt := stripHTML(sent.Text)
		reply := Message{From: &User{ID: h.BotID}, Chat: Chat{ID: actor.Value, Type: "private"}, Text: &prompt, ReplyMarkup: &sent.Markup}
		msg := &Message{From: &User{ID: actor.Value}, Chat: reply.Chat, Text: strPtr("query"), ReplyToMessage: &reply}
		if err = chats.SetDMSession(t.Context(), actor, b); err != nil {
			t.Fatal(err)
		}
		group, ok, err := h.privateCommandGroup(t.Context(), msg, actor)
		if err != nil || !ok || group.ChatID != a {
			t.Fatal("search moved to another group", test.entry, err)
		}
		reject := func() {
			t.Helper()
			if _, ok, err := h.privateCommandGroup(t.Context(), msg, actor); ok || err != chat.ErrAccessDenied {
				t.Fatal("accepted invalid prompt", test.entry)
			}
		}
		reply.ReplyMarkup = nil
		reject()
		reply.ReplyMarkup = &sent.Markup
		reply.From.ID = actor.Value
		reject()
		reply.From.ID = h.BotID
		reply.ForwardOrigin = &struct{}{}
		reject()
		reply.ForwardOrigin = nil
		roles[a] = chat.RoleMember
		reject()
		roles[a] = chat.RoleAdministrator
	}
	if len(*calls) != 0 {
		t.Fatal("Mini App prompt sent to Telegram")
	}
}
