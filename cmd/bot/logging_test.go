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

	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/platform/common"
)

func TestOperationalLogging(t *testing.T) {
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() { slog.SetDefault(previous); log.SetOutput(writer); log.SetFlags(flags) })
	var out bytes.Buffer
	logger := installLogger(&out, slog.LevelDebug)
	const private = "SYNTHETIC_PRIVATE_VALUE"
	logger.With("chatId", 1234567, "attempts", 3, "unknown", private).WithGroup(private).
		Warn("operation failed", "error", fmt.Errorf("%s: %w", private, &telegram.APIError{Message: private, ErrorCode: 429}),
			"who", private, "panic", private, "userId", 1234567, "pending", 4, "count", private, "url", private, "msg", private,
			slog.Group(private, "rows", 1234567), "data", map[string]string{"text": private})
	slog.Error("failed", "error", errors.New(private), "commit", private, "version", private)
	logger.With("version", version).Info("build", "commit", commit)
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
	if !strings.Contains(out.String(), `"version":"`+version+`"`) || !strings.Contains(out.String(), `"commit":"`+commit+`"`) {
		t.Fatal("lost build metadata")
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
		if got := common.OperationalFailure(err); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestRosterCounterPrivacy(t *testing.T) {
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() { slog.SetDefault(previous); log.SetOutput(writer); log.SetFlags(flags) })
	var buf bytes.Buffer
	logger := installLogger(&buf, slog.LevelInfo)
	for _, key := range []string{"rostersEmpty", "rostersFiltered", "rostersDuplicate", "rostersMissing"} {
		for _, v := range []any{0, 7, -1, "private", true} {
			buf.Reset()
			logger.Info("rosters stored", key, v, "teamId", 1234567)
			var got map[string]any
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			value, present := got[key]
			n, isInt := v.(int)
			if present != (isInt && n >= 0) || present && value != float64(n) || got["teamId"] != nil {
				t.Fatal("unexpected counter filter", key)
			}
		}
	}
}
