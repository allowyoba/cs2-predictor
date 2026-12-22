package main

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"strconv"

	"cs2predictor/internal/adapter/telegram"
)

func installLogger(w io.Writer, level slog.Level) *slog.Logger {
	logger := slog.New(operationalHandler{slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})})
	slog.SetDefault(logger)
	// net/http and dependencies may put entire requests in unstructured lines.
	log.SetOutput(libraryLog{logger})
	return logger
}

type libraryLog struct{ logger *slog.Logger }

func (l libraryLog) Write(p []byte) (int, error) {
	l.logger.Debug("library diagnostic omitted")
	return len(p), nil
}

// Call sites use fixed operation descriptions. Only allow aggregate fields
// through, including those added by Logger.With before the call.
type operationalHandler struct{ slog.Handler }

func (h operationalHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		if safe, ok := operationalAttr(a); ok {
			clean.AddAttrs(safe)
		}
		return true
	})
	return h.Handler.Handle(ctx, clean)
}

func (h operationalHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	safe := attrs[:0]
	for _, a := range attrs {
		if field, ok := operationalAttr(a); ok {
			safe = append(safe, field)
		}
	}
	return operationalHandler{h.Handler.WithAttrs(safe)}
}

func (h operationalHandler) WithGroup(string) slog.Handler { return h }

func operationalAttr(a slog.Attr) (slog.Attr, bool) {
	switch a.Key {
	case "error", "fetchError":
		err, ok := a.Value.Any().(error)
		if ok {
			return slog.String(a.Key, operationalFailure(err)), true
		}
	case "count", "pending", "matches", "teams", "succeeded", "attempted", "failed", "events",
		"checked", "closed", "stored", "unchanged", "considered", "fetched", "matched", "unmatched",
		"rows", "maxRows", "rowsDeleted", "attempts", "asked", "failedGames", "answered", "buttons",
		"limit", "fraction", "measured", "fetchDuration", "applyDuration", "missingPollUpdates", "partial":
		switch a.Value.Kind() {
		case slog.KindInt64, slog.KindUint64, slog.KindBool, slog.KindDuration, slog.KindFloat64:
			return a, true
		}
	case "version":
		return a, a.Value.Kind() == slog.KindString && a.Value.String() == version
	case "commit":
		return a, a.Value.Kind() == slog.KindString && a.Value.String() == commit
	}
	return slog.Attr{}, false
}

func operationalFailure(err error) string {
	var api *telegram.APIError
	var network net.Error
	var database interface{ SQLState() string }
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &api) && api != nil:
		if api.ErrorCode >= 400 && api.ErrorCode <= 599 {
			return "telegram_" + strconv.Itoa(api.ErrorCode)
		}
		return "telegram"
	case errors.As(err, &database):
		return "database"
	case errors.As(err, &network):
		return "network"
	default:
		return "other"
	}
}
