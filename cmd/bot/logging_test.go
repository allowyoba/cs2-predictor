package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"testing"

	"cs2predictor/internal/adapter/telegram"
)

func TestOperationalLogging(t *testing.T) {
	previous, writer := slog.Default(), log.Writer()
	t.Cleanup(func() { slog.SetDefault(previous); log.SetOutput(writer) })
	var out bytes.Buffer
	logger := installLogger(&out, slog.LevelDebug)
	const private = "SYNTHETIC_PRIVATE_VALUE"
	logger.With("chatId", 1234567, "attempts", 3, "unknown", private).WithGroup(private).
		Warn("operation failed", "error", fmt.Errorf("%s: %w", private, &telegram.APIError{Message: private, ErrorCode: 429}),
			"who", private, "panic", private, "userId", 1234567, "pending", 4, "count", private, "url", private, "msg", private,
			slog.Group(private, "rows", 1234567), "data", map[string]string{"text": private})
	slog.Error("failed", "error", errors.New(private), "commit", private, "version", private)
	log.Print(private)
	if strings.Contains(out.String(), private) || strings.Contains(out.String(), "1234567") {
		t.Fatal("private attributes appeared in logs")
	}
	var first struct {
		Attempts int
		Pending  int
		Error    string
	}
	if err := json.NewDecoder(&out).Decode(&first); err != nil || first.Attempts != 3 || first.Pending != 4 || first.Error != "telegram_429" {
		t.Fatal("missing operational fields")
	}
	if !strings.Contains(out.String(), "library diagnostic omitted") {
		t.Fatal("library logging bypassed the filter")
	}
}

func TestOperationalFailure(t *testing.T) {
	for err, want := range map[error]string{
		fmt.Errorf("operation: %w", context.Canceled): "canceled",
		context.DeadlineExceeded:                      "timeout",
		&telegram.APIError{ErrorCode: 1234567}:        "telegram",
		errors.New("unclassified"):                    "other",
	} {
		if got := operationalFailure(err); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
