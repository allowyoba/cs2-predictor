package common

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestOperationalFailureNeverEchoesPayload(t *testing.T) {
	for raw, want := range map[string]string{
		"sensitive endpoint containing a private chat": "other",
		"provider: HTTP 401 body with credentials":     "http_401",
		"https://example.invalid/401?data=hidden":      "other",
		"telegram_401 not-a-code":                      "other", "telegram_429": "telegram_429", "http_599": "http_599",
		"http_5000": "other", "network\\nsecret": "other", "connection refused on private host": "network",
		"context deadline exceeded": "timeout", "Webhook allowed_updates must include poll and poll_answer": "missing_poll_updates",
	} {
		got := OperationalFailure(errors.New(raw))
		if got != want || FailureCategory(got) != got {
			t.Fatal("unbounded or unstable error category")
		}
	}
	if OperationalFailure(fmt.Errorf("private: %w", context.Canceled)) != "canceled" {
		t.Fatal("lost typed failure")
	}
}
