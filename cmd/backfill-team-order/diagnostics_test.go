package main

import (
	"bytes"
	"log"
	"log/slog"
	"strings"
	"testing"
)

func restoreLogger(t *testing.T) {
	t.Helper()
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() { slog.SetDefault(previous); log.SetOutput(writer); log.SetFlags(flags) })
}

func TestRepairDiagnostics(t *testing.T) {
	restoreLogger(t)
	const private = "PRIVATE_CLI_MARKER"
	t.Setenv("DATABASE_POOL_SIZE", private)
	for _, test := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 1, "load configuration failed"},
		{[]string{"-apply=" + private}, 2, "-apply"},
		{[]string{"-" + private}, 2, "-apply"},
		{[]string{"-apply", private}, 2, "-apply"},
		{[]string{"-help"}, 0, "-apply"},
	} {
		var out bytes.Buffer
		code := execute(test.args, &out, &out)
		if code != test.code || !strings.Contains(out.String(), test.want) || strings.Contains(out.String(), private) {
			t.Fatalf("unsafe or missing repair diagnostic, exit code %d", code)
		}
	}
}
