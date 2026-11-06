package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/platform/common"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAnnualNativePollContract(t *testing.T) {
	var calls []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
		}
		calls = append(calls, m)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/sendPoll") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42,"poll":{"id":"annual-poll"}}}`))
		} else {
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	g := &ElectionGateway{Client: h.Client, Chats: chats, Texts: h.Texts}
	topic := int64(10)
	b := election.Ballot{ChatID: -100, Year: 2026, Round: 1, TopicID: &topic, Deadline: time.Now().Add(72 * time.Hour), Candidates: []election.Candidate{}}
	for i := int64(1); i <= 3; i++ {
		b.Candidates = append(b.Candidates, election.Candidate{UserID: i, Name: "Same name", Points: 100, Predictions: 50, Correct: 30, Exact: 10, Podiums: 1})
	}
	id, msg, err := g.OpenElection(context.Background(), chat.Settings{ChatID: common.ChatID{Value: -100}, Locale: common.LocaleRU}, b)
	if err != nil || id != "annual-poll" || msg != 42 {
		t.Fatalf("open %s %d %v calls=%+v", id, msg, err, calls)
	}
	m := calls[0]
	if m["is_anonymous"] != true || m["hide_results_until_closes"] != true || m["shuffle_options"] != true || m["allows_multiple_answers"] != false || m["close_date"] != float64(b.Deadline.Unix()) {
		t.Fatalf("native contract: %+v", m)
	}
	options := m["options"].([]any)
	if len(options) != 3 || options[0].(map[string]any)["text"] == options[1].(map[string]any)["text"] {
		t.Fatal("ambiguous finalists")
	}
	if len(calls) != 2 || calls[1]["disable_notification"] != true {
		t.Fatalf("silent pin: %+v", calls)
	}
}
