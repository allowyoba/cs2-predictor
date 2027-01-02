package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type testMatchAttempts struct {
	held      bool
	confirmed bool
}

func (s *testMatchAttempts) ClaimMatchPoll(context.Context, common.PollID) (string, error) {
	if s.held {
		return "", nil
	}
	s.held = true
	return "attempt", nil
}
func (s *testMatchAttempts) RecordMatchPollReceipt(ctx context.Context, _ common.PollID, token, poll string, message int64, _ *prediction.Publication) error {
	if !s.held || ctx.Err() != nil || token != "attempt" || poll == "" || message <= 0 {
		return errors.New("bad receipt")
	}
	return nil
}
func (s *testMatchAttempts) FinishMatchPoll(_ context.Context, _ common.PollID, token string, confirmed bool) error {
	if !s.held || token != "attempt" {
		return errors.New("wrong owner")
	}
	s.held = false
	s.confirmed = confirmed
	return nil
}
func TestMatchPollAttempt(t *testing.T) {
	for _, tc := range []struct {
		name, body     string
		err            error
		retry, success bool
	}{
		{"disconnect", "", io.ErrUnexpectedEOF, false, false},
		{"timeout", "", context.DeadlineExceeded, false, false},
		{"server error", "", &APIError{ErrorCode: 502, Message: "topic"}, false, false},
		{"empty receipt", "{}", nil, false, false},
		{"missing poll", `{"message_id":2}`, nil, false, false},
		{"missing message", `{"poll":{"id":"a"}}`, nil, false, false},
		{"rate limit", "", &APIError{ErrorCode: 429}, true, false},
		{"rejected", "", &APIError{ErrorCode: 400}, true, false},
		{"confirmed", `{"message_id":2,"poll":{"id":"a"}}`, nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := new(testMatchAttempts)
			id := common.NewPollID()
			calls := 0
			attempt := func() error {
				_, err := sendMatchPollOnce(context.Background(), store, id, prediction.Publication{}, func() (json.RawMessage, error) {
					calls++
					return json.RawMessage(tc.body), tc.err
				})
				return err
			}
			err := attempt()
			if tc.success {
				if err != nil || !store.confirmed || store.held {
					t.Fatal("unconfirmed success")
				}
				return
			}
			if err == nil || store.confirmed {
				t.Fatal("failure counted as delivered")
			}
			second := attempt()
			if tc.retry {
				if calls != 2 || !errors.Is(second, tc.err) {
					t.Fatal("refusal not retried")
				}
			} else if calls != 1 || !errors.Is(second, prediction.ErrPollUnconfirmed) || !errors.Is(err, prediction.ErrPollUnconfirmed) {
				t.Fatal("unsafe retry")
			}
		})
	}
}

func TestPollCancelledBeforeTransportReleasesClaim(t *testing.T) {
	client := NewClient(Config{Token: "fixture"}, nil)
	store := new(testMatchAttempts)
	id := common.NewPollID()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := sendMatchPollOnce(ctx, store, id, prediction.Publication{}, func() (json.RawMessage, error) {
		return client.Call(ctx, "sendPoll", map[string]any{})
	})
	if !errors.Is(err, context.Canceled) || store.held {
		t.Fatal("cancelled before sending but held the claim")
	}
	_, err = sendMatchPollOnce(context.Background(), store, id, prediction.Publication{}, func() (json.RawMessage, error) {
		return json.RawMessage(`{"message_id":3,"poll":{"id":"recovered"}}`), nil
	})
	if err != nil || !store.confirmed {
		t.Fatal("recovery failed")
	}
}

func TestPollTransportDoesNotReplayUncertainSend(t *testing.T) {
	for _, status := range []int{307, 308, 502, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) > 1 {
					_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":2,"poll":{"id":"duplicate"}}}`)
					return
				}
				w.Header().Set("Location", "/second")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"CHAT_SEND_PHOTOS_FORBIDDEN"}`)
			}))
			defer server.Close()
			client := NewClient(Config{BaseURL: server.URL, Token: "test"}, server.Client())
			store := new(testMatchAttempts)
			id := common.NewPollID()
			ctx := context.Background()
			for range 2 {
				_, err := sendMatchPollOnce(ctx, store, id, prediction.Publication{}, func() (json.RawMessage, error) {
					return callPoll(ctx, client, map[string]any{"chat_id": -1, "question": "A?", "media": map[string]any{"type": "photo", "media": "example"}})
				})
				if !errors.Is(err, prediction.ErrPollUnconfirmed) || calls.Load() != 1 || !store.held {
					t.Fatalf("requests=%d reserved=%v", calls.Load(), store.held)
				}
			}
		})
	}
}
