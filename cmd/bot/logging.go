package main

import (
	"io"
	"log/slog"

	"cybersport-predictor/cmd/internal/diagnostics"
)

func installLogger(w io.Writer, level slog.Level) *slog.Logger {
	return diagnostics.InstallLogger(w, level, version, commit)
}
