package telegram

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"cybersport-predictor/internal/platform/common"
)

type testMenuState struct {
	known map[string]string
	until time.Time
}

func (s *testMenuState) WithMenuState(ctx context.Context, _ int64, fn func(context.Context, map[string]string) error) error {
	if s.until.After(time.Now()) {
		return common.Deferred(s.until, "cooldown")
	}
	return fn(ctx, s.known)
}
func (s *testMenuState) RecordMenu(_ context.Context, _ int64, slot, digest string, until time.Time) error {
	if slot == "cooldown" {
		s.until = until
		return nil
	}
	s.known[slot] = digest
	return nil
}

func TestMenuSetupPartialRecovery(t *testing.T) {
	for _, test := range []struct {
		name, reply string
		before      int32
	}{
		{"refusal", `{"ok":false,"error_code":400}`, 13},
		{"unconfirmed", `{"ok":true,"result":false}`, 5},
		{"unavailable", `{"ok":false,"error_code":503}`, 5},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reply := `{"ok":true,"result":true}`
				if calls.Add(1) == 5 {
					reply = test.reply
				}
				_, _ = w.Write([]byte(reply))
			}))
			defer server.Close()
			c := NewClient(Config{Token: "101:fixture", BaseURL: server.URL}, server.Client())
			store := &testMenuState{known: map[string]string{}}
			c.sleep = func(_ context.Context, d time.Duration) error {
				if d != time.Minute || calls.Load() != test.before {
					t.Fatal("unexpected retry policy")
				}
				return nil
			}
			c.SyncMenu(t.Context(), store, "", time.Second, slog.Default())
			if calls.Load() != 14 || len(store.known) != 13 {
				t.Fatal("repeated confirmed calls or missing receipts")
			}
		})
	}
}

func TestMenuSetupHonorsCooldown(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"parameters":{"retry_after":300}}`))
	}))
	defer server.Close()
	store := &testMenuState{known: map[string]string{}}
	start := time.Now()
	for range 2 {
		c := NewClient(Config{Token: "101:fixture", BaseURL: server.URL}, server.Client())
		if _, ok := errors.AsType[*common.DeferredError](c.syncMenuOnce(t.Context(), store, "")); !ok {
			t.Fatal("missing deferral")
		}
	}
	if calls.Load() != 1 || store.until.Before(start.Add(300*time.Second)) {
		t.Fatal("cooldown lost across restart")
	}
}
