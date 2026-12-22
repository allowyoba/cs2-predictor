package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

type surveyCapture struct {
	common.Outbox
	settingsSurveyStore
	results []common.SurveyClosure
	sent    bool
}

func (c *surveyCapture) CompleteSettingsSurvey(_ context.Context, result common.SurveyClosure) (bool, error) {
	c.results = append(c.results, result)
	return true, nil
}
func (c *surveyCapture) SurveyResultSent(context.Context, string) (bool, error) { return c.sent, nil }
func (c *surveyCapture) MarkSurveyResultSent(context.Context, string) error {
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
	if len(store.results) != 1 || store.results[0].Counts[1] != 3 || store.results[0].Options[0] != "A" {
		t.Fatalf("closures=%v", store.results)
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
	if len(*calls) != 1 {
		t.Fatalf("send count %d", len(*calls))
	}
}

func TestSurveyClosureRejectsIncompleteTotals(t *testing.T) {
	for _, raw := range []string{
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
