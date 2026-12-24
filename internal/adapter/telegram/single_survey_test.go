package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

type oneOffStore struct{ *testSetupStore }

func (s oneOffStore) QueueSetupSurvey(ctx context.Context, id common.ChatID, key, payload string) (bool, error) {
	for _, k := range s.keys {
		if k == key {
			return false, nil
		}
	}
	return s.testSetupStore.QueueSetupSurvey(ctx, id, key, payload)
}
func TestSingleSurveyBindsPreviewAndQueuesOnce(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -1000000000883})
	s.Active = true
	topic, other := int64(45), int64(46)
	s.Title = "Demo <&>"
	s.DefaultTopicID = &topic
	chats.settings[s.ChatID.Value] = s
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	now := time.Now().UTC().Truncate(time.Second)
	h.Clock = common.FixedClock(now)
	store := oneOffStore{&testSetupStore{receipts: map[string]surveyResult{}}}
	h.Outbox = store
	cb := &CallbackQuery{ID: "start", From: User{ID: 99}, Message: &Message{MessageID: 5, Chat: Chat{ID: 99, Type: "private"}}}
	run := func(key string) {
		t.Helper()
		if _, err := h.routeCallback(t.Context(), cb, s, key); err != nil {
			t.Fatal(err)
		}
	}
	preview := func(index string) string {
		t.Helper()
		n := len(*calls)
		run("settings:survey:preview:" + index)
		msgs := (*calls)[n:]
		buttons, _ := findKeyboardButtons(msgs)
		for _, key := range buttons {
			if !strings.HasPrefix(key, "settings:survey:send:") {
				continue
			}
			if len(chatScope(common.ChatID{Value: -9223372036854775808}).prefix()+key) > callbackDataLimit {
				t.Fatal("unscoped send")
			}
			return key
		}
		t.Fatal("missing confirmation")
		return ""
	}
	send := preview("5")
	if msg := stringValue((*calls)[0]["text"]); !strings.Contains(msg, "Demo &lt;&amp;&gt;") || !strings.Contains(msg, "#45") {
		t.Fatal("destination missing from preview")
	}
	run("settings:survey:send:5")
	run(send + "a")
	run(strings.Replace(send, ":5:", ":6:", 1))
	cb.From.ID = 100
	run(send)
	cb.From.ID = 99
	previous := s
	s.DefaultTopicID = &other
	run(send)
	s = previous
	s.Locale = common.LocaleEN
	run(send)
	s = previous
	s.ChatID.Value--
	run(send)
	s = previous
	h.Clock = common.FixedClock(now.Add(24 * time.Hour))
	run(send)
	if len(store.jobs) != 0 {
		t.Fatal("stale confirmation queued")
	}
	h.Clock = common.FixedClock(now)
	run(send)
	run(send)
	if len(store.jobs) != 1 {
		t.Fatal("double click bypassed queue protection")
	}
	for _, req := range *calls {
		if _, ok := req["question"]; ok {
			t.Fatal("sent a poll outside the queue")
		}
	}
	var q queuedSetupSurvey
	if json.Unmarshal([]byte(store.jobs[0].Payload), &q) != nil || q.RequestedBy != 99 || q.Topic == nil || *q.Topic != topic || !q.Multiple || q.QuestionKey != "5" || len(q.SetupKey) > 16 || q.InTopic {
		t.Fatal("invalid job")
	}
	if !q.matchesDestination(&s) {
		t.Fatal("original destination not accepted")
	}
	s.DefaultTopicID = &other
	if q.matchesDestination(&s) {
		t.Fatal("delivery followed a changed topic")
	}
	h.Clock = common.FixedClock(now.Add(time.Hour))
	cb.Message.Chat = Chat{ID: s.ChatID.Value, Type: "supergroup"}
	cb.Message.MessageThreadID = &topic
	send = preview("13")
	cb.Message.MessageThreadID = &other
	run(send)
	if len(store.jobs) != 1 {
		t.Fatal("changed the topic after preview")
	}
	cb.Message.MessageThreadID = &topic
	run(send)
	if len(store.jobs) != 2 {
		t.Fatal("missing explicit topic")
	}
	var local queuedSetupSurvey
	if json.Unmarshal([]byte(store.jobs[1].Payload), &local) != nil || !local.InTopic || *local.Topic != topic || !local.matchesDestination(&s) || local.Multiple {
		t.Fatal("lost explicit topic")
	}
}
func TestSingleSurveyRechecksDelegatedPermission(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -1000000000883})
	id := s.ChatID.Value
	actor := common.UserID{Value: 42}
	store := oneOffStore{&testSetupStore{receipts: map[string]surveyResult{}}}
	h.Outbox = store
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	chats.moderators[[2]int64{id, actor.Value}] = true
	chats.permissions[[2]int64{id, actor.Value}] = []chat.Permission{chat.PermissionManageGroupSettings}
	cb := func(key string) (common.MenuView, error) {
		return h.Menu(t.Context(), actor, s.Locale, common.MenuAction{Callback: chatScope(s.ChatID).prefix() + key})
	}
	denied := func(key string) {
		t.Helper()
		view, err := cb(key)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(view)
		if !strings.Contains(string(raw), h.Texts.Get("error.forbidden", h.userLocale(t.Context(), actor))) || strings.Contains(string(raw), "setup:review:") {
			t.Fatal("missing permission denial")
		}
	}
	denied("setup:pick:1")
	view, err := cb("settings:survey:preview:1")
	if err != nil {
		t.Fatal(err)
	}
	var send string
	for _, r := range view.Messages {
		var msg struct {
			Keyboard InlineKeyboard `json:"reply_markup"`
		}
		if err := json.Unmarshal(r, &msg); err != nil {
			t.Fatal(err)
		}
		for _, row := range msg.Keyboard.InlineKeyboard {
			for _, b := range row {
				if b.CallbackData == nil {
					continue
				}
				scope, key := splitCallbackScope(*b.CallbackData)
				if strings.HasPrefix(key, "settings:survey:send:") && scope.chatID != nil && *scope.chatID == s.ChatID {
					send = key
				}
			}
		}
	}
	if send == "" {
		t.Fatal("no scoped confirmation")
	}
	receipt, err := cb(send)
	if err != nil || len(store.jobs) != 1 || len(*calls) != 0 {
		t.Fatal("Mini App did not queue silently", err)
	}
	encoded, _ := json.Marshal(receipt)
	if !strings.Contains(string(encoded), h.Texts.Get("survey.queued", s.Locale)) || strings.Contains(string(encoded), "settings:survey:send:") {
		t.Fatal("expected a receipt without a second send button")
	}
	var q queuedSetupSurvey
	if json.Unmarshal([]byte(store.jobs[0].Payload), &q) != nil {
		t.Fatal("bad job")
	}
	if ok, err := q.allowed(t.Context(), h.Authorization); err != nil || !ok {
		t.Fatal("delegate refused", err)
	}
	delete(chats.permissions, [2]int64{id, actor.Value})
	p := SetupSurveyPublisher{Client: h.Client, Clock: h.Clock, Chats: chats, Store: store, Authorization: h.Authorization}
	var discarded *common.DiscardedError
	if err := p.Publish(t.Context(), store.jobs[0]); !errors.As(err, &discarded) || len(*calls) != 0 {
		t.Fatal("role was not rechecked", err)
	}
	denied(send)
	if len(store.jobs) != 1 {
		t.Fatal("old preview retained access")
	}
}
