// Package diagnostics keeps operator diagnostics separate from application data.
package diagnostics

import (
	"context"
	"io"
	"log"
	"log/slog"

	"cybersport-predictor/internal/platform/common"
)

// InstallLogger filters structured fields and suppresses unstructured library output.
// Log messages must be fixed operation descriptions.
func InstallLogger(w io.Writer, level slog.Level, version, commit string) *slog.Logger {
	logger := slog.New(operationalHandler{
		Handler: slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level}),
		version: version, commit: commit,
	})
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
type operationalHandler struct {
	slog.Handler
	version, commit string
}

func (h operationalHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		if safe, ok := h.operationalAttr(a); ok {
			clean.AddAttrs(safe)
		}
		return true
	})
	return h.Handler.Handle(ctx, clean)
}

func (h operationalHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	safe := attrs[:0]
	for _, a := range attrs {
		if field, ok := h.operationalAttr(a); ok {
			safe = append(safe, field)
		}
	}
	h.Handler = h.Handler.WithAttrs(safe)
	return h
}

func (h operationalHandler) WithGroup(string) slog.Handler { return h }

func (h operationalHandler) operationalAttr(a slog.Attr) (slog.Attr, bool) {
	switch a.Key {
	case "error", "fetchError":
		err, ok := a.Value.Any().(error)
		if ok {
			return slog.String(a.Key, common.OperationalFailure(err)), true
		}
	case "rostersEmpty", "rostersFiltered", "rostersDuplicate", "rostersMissing":
		return a, a.Value.Kind() == slog.KindInt64 && a.Value.Int64() >= 0
	case "dryRun":
		return a, a.Value.Kind() == slog.KindBool
	case "polls", "count", "pending", "matches", "teams", "succeeded", "attempted", "failed", "events",
		"checked", "closed", "stored", "unchanged", "considered", "fetched", "matched", "unmatched",
		"rows", "maxRows", "rowsDeleted", "attempts", "asked", "failedGames", "answered", "buttons",
		"limit", "fraction", "measured", "fetchDuration", "applyDuration", "missingPollUpdates", "partial":
		switch a.Value.Kind() {
		case slog.KindInt64, slog.KindUint64, slog.KindBool, slog.KindDuration, slog.KindFloat64:
			return a, true
		}
	case "version":
		return a, a.Value.Kind() == slog.KindString && h.version != "" && a.Value.String() == h.version
	case "commit":
		return a, a.Value.Kind() == slog.KindString && h.commit != "" && a.Value.String() == h.commit
	}
	return slog.Attr{}, false
}
