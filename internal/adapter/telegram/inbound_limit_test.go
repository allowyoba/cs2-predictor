package telegram

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestInboundLimiter_NilDisablesThrottling(t *testing.T) {
	var l *InboundLimiter
	for i := 0; i < 100; i++ {
		if !l.Allow(1) {
			t.Fatal("nil InboundLimiter should always allow")
		}
	}
}

func TestInboundLimiter_AllowsBurstThenBlocks(t *testing.T) {
	l := NewInboundLimiter(1, 2) // 1/s, burst 2
	now := time.Now()
	l.now = func() time.Time { return now }

	first := l.Allow(1)
	second := l.Allow(1)
	if !first || !second {
		t.Fatalf("expected the initial burst of 2 to be allowed, got %v then %v", first, second)
	}
	if l.Allow(1) {
		t.Fatal("expected the 3rd immediate call to be throttled")
	}

	// A different user has their own, untouched bucket.
	if !l.Allow(2) {
		t.Fatal("expected a different user's bucket to be independent")
	}

	// After the refill interval, the first user's bucket has a token again.
	now = now.Add(time.Second)
	if !l.Allow(1) {
		t.Fatal("expected a token to be available after the refill interval")
	}
}

func TestInboundLimiter_GCDropsIdleUsersAfterTTL(t *testing.T) {
	l := NewInboundLimiter(1, 1)
	now := time.Now()
	l.now = func() time.Time { return now }
	l.Allow(1)
	if len(l.perKey) != 1 {
		t.Fatalf("expected one tracked user, got %d", len(l.perKey))
	}

	now = now.Add(inboundLimiterTTL + time.Minute)
	l.Allow(2) // triggers a GC sweep as a side effect
	if _, stillTracked := l.perKey[1]; stillTracked {
		t.Fatal("expected the idle user's limiter to be garbage collected")
	}
}

func TestUpdateActor(t *testing.T) {
	if _, ok := updateActor(Update{}); ok {
		t.Fatal("expected an empty update to have no attributable actor")
	}
	if id, ok := updateActor(Update{Message: &Message{From: &User{ID: 7}}}); !ok || id != 7 {
		t.Fatalf("message actor = %v, %v, want 7, true", id, ok)
	}
	if id, ok := updateActor(Update{CallbackQuery: &CallbackQuery{From: User{ID: 8}}}); !ok || id != 8 {
		t.Fatalf("callback actor = %v, %v, want 8, true", id, ok)
	}
	if id, ok := updateActor(Update{PollAnswer: &PollAnswer{User: User{ID: 9}}}); ok {
		t.Fatalf("poll answer unexpectedly entered the interaction limiter for user %d", id)
	}
}

// TestHandle_DropsUpdatesOverTheInboundLimit is the end-to-end check: a
// flood of messages from the same user past the configured burst is
// dropped silently (no error, no dispatch), while a different user is
// unaffected.
func TestHandle_DropsUpdatesOverTheInboundLimit(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	handler.InboundLimiter = NewInboundLimiter(1, 1) // burst of exactly 1
	_, _ = chats.Save(context.Background(), chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true})

	text := "/help"
	from := User{ID: 1, FirstName: "Flooder"}
	for i := 0; i < 5; i++ {
		update := Update{UpdateID: int64(i + 1), Message: &Message{MessageID: int64(i + 1), Chat: Chat{ID: -1, Type: "group"}, Text: &text, From: &from}}
		if err := handler.Handle(context.Background(), update); err != nil {
			t.Fatal(err)
		}
	}
	sends := 0
	for _, c := range *calls {
		if c["__method"] == "sendMessage" {
			sends++
		}
	}
	if sends != 1 {
		t.Fatalf("expected exactly 1 reply out of 5 rapid updates from the same user, got %d", sends)
	}

	other := User{ID: 2, FirstName: "Someone else"}
	update := Update{UpdateID: 100, Message: &Message{MessageID: 100, Chat: Chat{ID: -1, Type: "group"}, Text: &text, From: &other}}
	if err := handler.Handle(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	sends = 0
	for _, c := range *calls {
		if c["__method"] == "sendMessage" {
			sends++
		}
	}
	if sends != 2 {
		t.Fatalf("expected a different user's request to go through independently, got %d total sends", sends)
	}
}

type inboundVoteProbe struct {
	prediction.Repository
	pollIDs []string
}

func (p *inboundVoteProbe) FindByTelegramPollID(_ context.Context, id string) (*prediction.Poll, error) {
	p.pollIDs = append(p.pollIDs, id)
	return nil, nil
}

func TestPollAnswersReachPredictionServiceWithEmptyInteractionBucket(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	now := time.Now()
	limiter := NewInboundLimiter(1, 1)
	handler.InboundLimiter = limiter
	limiter.now = func() time.Time { return now }
	if !limiter.Allow(9) {
		t.Fatal("could not consume the interaction token")
	}
	probe := &inboundVoteProbe{}
	handler.Predictions = prediction.NewService(probe, nil, common.FixedClock(now))
	for i, options := range [][]int{{0}, {1}, {}} {
		update := Update{UpdateID: int64(i + 1), PollAnswer: &PollAnswer{
			PollID: "test-poll", User: User{ID: 9}, OptionIDs: options,
		}}
		if err := handler.Handle(context.Background(), update); err != nil {
			t.Fatal(err)
		}
	}
	var anonymous Update
	if err := json.Unmarshal([]byte(`{"update_id":4,"poll_answer":{"poll_id":"test-poll","voter_chat":{"id":-5},"option_ids":[0]}}`), &anonymous); err != nil {
		t.Fatal(err)
	}
	if err := handler.Handle(context.Background(), anonymous); err != nil {
		t.Fatal(err)
	}

	for _, raw := range []string{
		`{"update_id":5,"poll_answer":{"poll_id":"test-poll","user":{"id":9}}}`,
		`{"update_id":6,"poll_answer":{"poll_id":"test-poll","user":{"id":9},"option_persistent_ids":["a"]}}`,
		`{"update_id":7,"poll_answer":{"poll_id":"test-poll","user":{"id":9},"option_ids":[0,1]}}`,
	} {
		var update Update
		if err := json.Unmarshal([]byte(raw), &update); err != nil {
			t.Fatal(err)
		}
		if err := handler.Handle(context.Background(), update); err != nil {
			t.Fatal(err)
		}
	}
	if len(probe.pollIDs) != 4 {
		t.Fatalf("prediction service received %d updates, want vote, change, withdrawal and persistent choice", len(probe.pollIDs))
	}
}

type interactionProbe struct{ calls int }

func (p *interactionProbe) Admit(_ context.Context, bot, user int64) (bool, error) {
	p.calls++
	if bot != 7 || user != 8 || p.calls == 1 {
		return false, context.DeadlineExceeded
	}
	return true, nil
}

func TestInteractionAdmissionRetry(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	probe := &interactionProbe{}
	h.InboundLimiter = probe
	h.BotID = 7
	text := "/help"
	u := Update{UpdateID: 9, Message: &Message{From: &User{ID: 8}, Chat: Chat{ID: 8, Type: "private"}, Text: &text}}
	if err := h.Handle(t.Context(), u); err == nil || len(*calls) != 0 {
		t.Fatal("failure acknowledged or dispatched")
	}
	for range 2 {
		if err := h.Handle(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	if probe.calls != 2 || len(*calls) == 0 {
		t.Fatal("retry not dispatched or duplicate charged")
	}
	for _, v := range []Update{
		{PollAnswer: &PollAnswer{User: User{ID: 8}}},
		{Message: &Message{From: &User{ID: 8}, SuccessfulPayment: &SuccessfulPayment{}}},
		{PreCheckoutQuery: &PreCheckoutQuery{}},
	} {
		if ok, err := h.admitInteraction(t.Context(), v); !ok || err != nil {
			t.Fatal("exemption lost")
		}
	}
	if probe.calls != 2 {
		t.Fatal("exempt update charged")
	}
}
