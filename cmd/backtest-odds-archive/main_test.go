package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const fixture = `{"fixture_id":"PRIVATE_CLI_MARKER","first_team_id":"one","second_team_id":"two","starts_at":"2026-01-02T00:00:00Z","available_at":"2026-01-02T01:00:00Z","format":"BEST_OF","size":3,"first":2,"second":1}`

func TestArchiveDiagnostics(t *testing.T) {
	const private = "PRIVATE_CLI_MARKER"
	args := []string{"-since", "2026-01-01"}
	badOdds := strings.TrimSuffix(fixture, "}") + `,"odds_history":{"fixtureId":"PRIVATE_CLI_MARKER","bookmakers":{"pinnacle":{"markets":{"1":{"outcomes":{"1":{"players":{"0":[{"createdAt":"PRIVATE_CLI_MARKER"}]}}}}}}}}}`
	for _, test := range []struct {
		args  []string
		input string
		code  int
		want  string
	}{
		{[]string{"-" + private}, "", 2, "-since"},
		{[]string{"-since", private}, "", 1, "-since"},
		{[]string{"-help"}, "", 0, "-bookmaker"},
		{args, fixture + "\n" + `{"starts_at":"PRIVATE_CLI_MARKER"}`, 1, "archive record 2: read or decode failed"},
		{args, badOdds, 1, "archive record 1: invalid odds history"},
		{args, fixture + fixture, 1, "archive record 2 repeats a fixture"},
	} {
		var out, diag bytes.Buffer
		code := execute(test.args, strings.NewReader(test.input), &out, &diag)
		if code != test.code || out.Len() != 0 || !strings.Contains(diag.String(), test.want) || strings.Contains(diag.String(), private) {
			t.Fatalf("unsafe or missing archive diagnostic for %s, exit code %d", test.want, code)
		}
	}
	var out, diag bytes.Buffer
	if execute(args, strings.NewReader(fixture), &out, &diag) != 0 || diag.Len() != 0 || !json.Valid(out.Bytes()) ||
		!strings.Contains(out.String(), `"first":2`) || strings.Contains(out.String(), private) {
		t.Fatal("expected a training row without fixture identifiers")
	}
}

type brokenStream struct{}

func (brokenStream) Read([]byte) (int, error)  { return 0, errors.New("PRIVATE_CLI_MARKER") }
func (brokenStream) Write([]byte) (int, error) { return 0, errors.New("PRIVATE_CLI_MARKER") }

func TestArchiveStreamErrors(t *testing.T) {
	args := []string{"-since", "2026-01-01"}
	var diag bytes.Buffer
	if execute(args, brokenStream{}, brokenStream{}, &diag) != 1 || !strings.Contains(diag.String(), "archive record 1") {
		t.Fatal("missing input error")
	}
	if execute(args, strings.NewReader(fixture), brokenStream{}, &diag) != 1 || !strings.Contains(diag.String(), "write training data failed") {
		t.Fatal("missing output error")
	}
	if strings.Contains(diag.String(), "PRIVATE_CLI_MARKER") {
		t.Fatal("stream error reached diagnostics")
	}
}
