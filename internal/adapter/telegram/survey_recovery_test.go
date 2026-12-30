package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type acceptedSurveyDelivery struct{}

func (acceptedSurveyDelivery) ClaimSurveyDelivery(context.Context, common.OutboxMessage) (string, error) {
	return "attempt", nil
}
func (acceptedSurveyDelivery) ReleaseSurveyDelivery(context.Context, common.OutboxMessage, string) error {
	return nil
}

type surveyCapture struct {
	acceptedSurveyDelivery
	common.Outbox
	settingsSurveyStore
	results    []common.SurveyClosure
	observed   int
	incomplete int
	sent       bool
	summaryID  int64
}

func (c *surveyCapture) RecordOpenSurvey(context.Context, string) error {
	c.observed++
	return nil
}

func (c *surveyCapture) RecordIncompleteSurvey(_ context.Context, _ string) error {
	c.incomplete++
	return nil
}
func (c *surveyCapture) CompleteSettingsSurvey(_ context.Context, result common.SurveyClosure) (bool, error) {
	c.results = append(c.results, result)
	return true, nil
}
func (c *surveyCapture) SurveyResultSent(context.Context, string) (bool, error) { return c.sent, nil }
func (c *surveyCapture) MarkSurveyResultSent(_ context.Context, _ string, messageID int64) error {
	c.summaryID = messageID
	c.sent = true
	return nil
}

const closedSurveySample = `{"id":"test","is_anonymous":true,"is_closed":true,"allows_multiple_answers":true,"total_voter_count":3,"options":[{"text":"A","voter_count":2},{"text":"B","voter_count":3}]}`

func TestClosedSurveyThroughWebhook(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	store := &surveyCapture{}
	h.Outbox = store
	handler := NewWebhookHandler(Config{WebhookSecret: "secret"}, h)
	for range 2 {
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"update_id":10,"poll":`+closedSurveySample+`}`))
		r.Header.Set("X-Telegram-Bot-Api-Secret-Token", "secret")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 204 {
			t.Fatalf("status %d", w.Code)
		}
	}
	if len(store.results) != 1 || store.results[0].Counts[1] != 3 || store.results[0].Options[0] != "A" ||
		store.results[0].TotalVoters == nil || *store.results[0].TotalVoters != 3 || !store.results[0].Multiple {
		t.Fatalf("closures=%v", store.results)
	}
}

func TestSurveyResultDoesNotLeaveOriginalTopic(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload["message_thread_id"] != float64(42) ||
			!strings.Contains(stringValue(payload["text"]), "Проголосовали — 3") {
			t.Error("summary leaked outside the topic or lost the participant count")
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"message thread not found"}`))
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	targetTestChat(t, h, chats, common.ChatID{Value: -883})
	store := &surveyCapture{}
	pub := SettingsSurveyPublisher{Client: h.Client, Chats: chats, Texts: h.Texts, Store: store}
	event := common.OutboxMessage{AggregateID: "test", Payload: `{"chatId":-883,"topic":42,"options":["A","B"],"counts":[2,3],"totalVoters":3,"multiple":true}`}
	var api *APIError
	if !errors.As(pub.Publish(t.Context(), event), &api) || !api.IsTopicUnavailable() || store.sent {
		t.Fatal("expected unresolved topic without a receipt")
	}
}

func TestSurveyReplyAndReplay(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	store := &surveyCapture{}
	h.Outbox = store
	id := common.ChatID{Value: -883}
	s := chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU, Timezone: "UTC"}
	if _, err := chats.Save(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	var p ElectionPoll
	if err := json.Unmarshal([]byte(closedSurveySample), &p); err != nil {
		t.Fatal(err)
	}
	group := Chat{ID: id.Value, Type: "supergroup"}
	msg := &Message{From: &User{ID: 99}, Chat: group, ReplyToMessage: &Message{Chat: group, MessageID: 42, Poll: &p}}
	if err := h.recoverSurvey(t.Context(), msg, s); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatalf("non-admin: %v", err)
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	if err := h.recoverSurvey(t.Context(), msg, s); err != nil {
		t.Fatal(err)
	}
	if len(store.results) != 1 || store.results[0].MessageID != 42 || store.results[0].ChatID != id {
		t.Fatal(store.results)
	}
	pub := SettingsSurveyPublisher{Client: h.Client, Chats: chats, Texts: h.Texts, Store: store}
	event := common.OutboxMessage{AggregateID: "test", Payload: `{"chatId":-883,"options":["A","B"],"counts":[2,3]}`}
	for range 2 {
		if err := pub.Publish(t.Context(), event); err != nil {
			t.Fatal(err)
		}
	}
	if len(*calls) != 1 || store.summaryID != 1 {
		t.Fatal("expected one summary and its message receipt")
	}
}

func TestSurveyClosureRejectsIncompleteTotals(t *testing.T) {
	for _, raw := range []string{
		strings.Replace(closedSurveySample, `"is_anonymous":true`, `"is_anonymous":false`, 1),
		strings.Replace(closedSurveySample, `"is_closed":true`, `"is_closed":false`, 1),
		strings.Replace(closedSurveySample, `"voter_count":3`, `"voter_count":0`, 1),
		strings.Replace(closedSurveySample, `"voter_count":2`, `"voter_count":null`, 1),
		strings.Replace(closedSurveySample, `"allows_multiple_answers":true`, `"allows_multiple_answers":false`, 1),
	} {
		var p ElectionPoll
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		if _, ok := p.surveyClosure(); ok {
			t.Fatal(raw)
		}
	}
}

func TestIncompleteClosureDoesNotPreventLaterTelegramResult(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	h, _ := newTestHandler(t, srv)
	store := &surveyCapture{}
	h.Outbox = store
	var poll ElectionPoll
	if err := json.Unmarshal([]byte(closedSurveySample), &poll); err != nil {
		t.Fatal(err)
	}
	first := poll.Options[0].VoterCount
	poll.Options[0].VoterCount = nil
	for i, closed := range []bool{false, true, true} {
		poll.IsClosed = closed
		if i == 2 {
			poll.Options[0].VoterCount = first
		}
		if err := h.Handle(t.Context(), Update{UpdateID: int64(50 + i), Poll: &poll}); err != nil {
			t.Fatal(err)
		}
		if i < 2 && len(store.results) > 0 {
			t.Fatal("accepted open or incomplete poll")
		}
	}
	if store.observed != 1 || store.incomplete != 1 || len(store.results) != 1 {
		t.Fatal("incorrect survey recovery")
	}
}

type unavailableSurveyChats struct {
	chat.Repository
	err error
}

func (r unavailableSurveyChats) Find(context.Context, common.ChatID) (*chat.Settings, error) {
	return nil, r.err
}

func TestSurveyLookupBeforeDelivery(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	store := &surveyCapture{}
	failure := errors.New("temporary chat lookup failure")
	pub := SettingsSurveyPublisher{Client: h.Client, Chats: unavailableSurveyChats{chats, failure}, Texts: h.Texts, Store: store}
	for _, topic := range []string{"null", "9"} {
		event := common.OutboxMessage{AggregateID: "test", Payload: `{"chatId":-883,"options":["A","B"],"counts":[1,2],"topic":` + topic + `}`}
		if err := pub.Publish(t.Context(), event); !errors.Is(err, failure) || len(*calls) != 0 || store.sent {
			t.Fatal("lookup failure before sending requires normal retry", err)
		}
	}
}
