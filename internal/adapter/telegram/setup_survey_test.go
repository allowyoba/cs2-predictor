package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type testSetupStore struct {
	common.Outbox
	settingsSurveyStore
	acceptedSurveyDelivery
	keys     []string
	jobs     []common.OutboxMessage
	receipts map[string]surveyResult
}

func (s *testSetupStore) QueueSetupSurvey(_ context.Context, _ common.ChatID, key, payload string) (bool, error) {
	s.keys = append(s.keys, key)
	s.jobs = append(s.jobs, common.OutboxMessage{Type: "telegram.setup-survey", Payload: payload})
	return true, nil
}

func (s *testSetupStore) SetupSurveySent(_ context.Context, _ common.ChatID, key string) (bool, error) {
	_, ok := s.receipts[key]
	return ok, nil
}

func (s *testSetupStore) TrackSettingsSurvey(ctx context.Context, poll string, id common.ChatID, data []byte) error {
	var q surveyResult
	if ctx.Err() != nil || poll == "" || json.Unmarshal(data, &q) != nil || q.ChatID != id.Value ||
		strings.Contains(string(data), "requestedBy") || strings.Contains(string(data), "counts") ||
		!strings.Contains(string(data), `"multiple":`) {
		return errors.New("invalid or unredacted receipt")
	}
	s.receipts[q.SetupKey] = q
	return nil
}

func TestSetupSurveyAdminConfirmation(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -100})
	s.Active = true
	store := &testSetupStore{}
	h.Outbox = store
	h.RunTx = func(ctx context.Context, f func(context.Context) error) error { return f(ctx) }
	cb := &CallbackQuery{ID: "setup", From: User{ID: 1}, Message: &Message{MessageID: 2, Chat: Chat{ID: s.ChatID.Value, Type: "group"}}}
	run := func(data string) error { _, err := h.routeCallback(t.Context(), cb, s, data); return err }
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleAdministrator})
	if err := run("ask:review:17"); err != nil {
		t.Fatal(err)
	}
	buttons, _ := findKeyboardButtons(*calls)
	var send string
	for _, b := range buttons {
		if strings.HasPrefix(b, "ask:send:") {
			send = b
		}
	}
	if send == "" || len(store.keys) > 0 {
		t.Fatalf("bad preview %v", buttons)
	}
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleMember})
	if err := run(send); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatalf("expected rejection, got %v", err)
	}
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleAdministrator})
	original := s.DefaultTopicID
	changed := int64(6789)
	s.DefaultTopicID = &changed
	if err := run(send); err != nil || len(store.keys) > 0 {
		t.Fatalf("stale confirmation %v %v", store.keys, err)
	}
	s.DefaultTopicID = original
	if err := run(send); err != nil || strings.Join(store.keys, ",") != "1,5" {
		t.Fatalf("selection %v %v", store.keys, err)
	}
}

func TestQueuedSetupSurveyRechecksPermissionAndDestination(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -100})
	store := &testSetupStore{}
	p := SetupSurveyPublisher{Client: h.Client, Clock: h.Clock, Chats: chats, Store: store, Authorization: h.Authorization}
	q := queuedSetupSurvey{surveyResult: surveyResult{ChatID: s.ChatID.Value, SetupKey: "1"}, Locale: s.Locale, RequestedBy: 42}
	check := func() {
		t.Helper()
		data, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		var discard *common.DiscardedError
		if !errors.As(p.Publish(t.Context(), common.OutboxMessage{Payload: string(data)}), &discard) || len(*calls) > 0 {
			t.Fatal("sent a stale setup question")
		}
	}
	p.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	check()
	p.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleLeft})
	check()
	failure := errors.New("temporary role lookup failure")
	p.Authorization = chat.NewAuthorizationService(chats, fakeMembership{err: failure})
	data, _ := json.Marshal(q)
	if !errors.Is(p.Publish(t.Context(), common.OutboxMessage{Payload: string(data)}), failure) || len(*calls) > 0 {
		t.Fatal("lookup failure must be retried without sending")
	}
	p.Authorization = h.Authorization
	topic, other := int64(45), int64(46)
	q.Topic = &topic
	check()
	s.DefaultTopicID = &other
	chats.settings[s.ChatID.Value] = s
	check()
	q.Topic = nil
	check()
	q.Topic = &other
	q.Locale = common.LocaleEN
	check()
	q.Locale = s.Locale
	q.RequestedBy = 0
	check()
	q.RequestedBy = 42
	s.Active = false
	chats.settings[s.ChatID.Value] = s
	check()
}

func TestOwnerSetupAllQuestionsAndReplay(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -100})
	topic := int64(45)
	s.DefaultTopicID = &topic
	chats.settings[s.ChatID.Value] = s
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleOwner})
	store := &testSetupStore{receipts: map[string]surveyResult{}}
	h.Outbox = store
	h.RunTx = func(ctx context.Context, f func(context.Context) error) error { return f(ctx) }
	cb := &CallbackQuery{ID: "start", From: User{ID: 99}, Message: &Message{MessageID: 2, Chat: Chat{ID: s.ChatID.Value, Type: "supergroup"}}}
	if _, err := h.routeCallback(t.Context(), cb, s, "ask:review:"+strconv.Itoa(setupAll)); err != nil {
		t.Fatal(err)
	}
	buttons, _ := findKeyboardButtons(*calls)
	for _, b := range buttons {
		if strings.HasPrefix(b, "ask:send:") {
			if _, err := h.routeCallback(t.Context(), cb, s, b); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(store.jobs) != 13 {
		t.Fatalf("expected 13 initial questions, got %d", len(store.jobs))
	}
	now := time.Date(2026, 1, 1, 19, 0, 0, 0, time.UTC)
	count := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if json.NewDecoder(r.Body).Decode(&req) != nil || !strings.HasSuffix(r.URL.Path, "/sendPoll") ||
			req["is_anonymous"] != true || req["allows_revoting"] != true || req["hide_results_until_closes"] != true ||
			req["message_thread_id"] != float64(topic) || req["chat_id"] != float64(s.ChatID.Value) ||
			req["allows_multiple_answers"] != (count == 4) || req["close_date"] != float64(now.Add(24*time.Hour).Unix()) ||
			req["requestedBy"] != nil || req["disable_notification"] != true {
			t.Error("unexpected Telegram survey request")
		}
		count++
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": count, "poll": map[string]string{"id": strconv.Itoa(count)}}})
	}))
	defer api.Close()
	client := NewClient(Config{BaseURL: api.URL, Token: "test-token"}, api.Client())
	p := SetupSurveyPublisher{Client: client, Clock: common.FixedClock(now), Chats: chats, Store: store, Authorization: h.Authorization}
	for i, job := range store.jobs {
		for range 2 {
			if err := p.Publish(silentDelivery(t.Context(), s.ChatID.Value), job); err != nil {
				t.Fatal(err)
			}
		}
		q := store.receipts[strconv.Itoa(i+1)]
		if q.Multiple != (i == 4) || q.MessageID != int64(i+1) || q.CloseDate != now.Add(24*time.Hour).Unix() || q.Topic == nil || *q.Topic != topic || len(q.Options) != surveyOptionCounts[i] {
			t.Fatalf("question %d lost tracking metadata", i+1)
		}
	}
	if count != 13 {
		t.Fatalf("expected 13 publications, got %d", count)
	}
}
