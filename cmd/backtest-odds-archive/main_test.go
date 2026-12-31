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

func TestArchiveDisciplineIsolation(t *testing.T) {
	if archiveTeamID("DOTA2", "one") == archiveTeamID("CS2", "one") {
		t.Fatal("cross-game team collision")
	}
	dota := strings.Replace(fixture, `"fixture_id"`, `"game":"DOTA2","fixture_id"`, 1)
	for _, tc := range []struct{ game, input string }{
		{"unknown", fixture}, {"DOTA2", fixture}, {"CS2", dota}, {"DOTA2", dota + fixture},
		{"CS2", strings.Replace(fixture, `,"second":1`, "", 1)},
		{"DOTA2", strings.Replace(dota, `"second":1`, `"second":null`, 1)},
	} {
		var out, diag bytes.Buffer
		if execute([]string{"-since", "2026-01-01", "-game", tc.game}, strings.NewReader(tc.input), &out, &diag) == 0 || out.Len() != 0 || strings.Contains(diag.String(), "PRIVATE_CLI_MARKER") {
			t.Fatal("accepted ambiguous result or mixed disciplines")
		}
	}
}

func TestDotaFixedTwoArchive(t *testing.T) {
	const draw = `{"game":"DOTA2","fixture_id":"f","first_team_id":"one","second_team_id":"two","starts_at":"2026-01-02T00:00:00Z","available_at":"2026-01-02T01:00:00Z","format":"FIXED_MAPS","size":2,"first":1,"second":1,"odds_history":{"fixtureId":"f","bookmakers":{"pinnacle":{"markets":{"167601":{"outcomes":{
    "167601":{"players":{"0":[{"id":1,"createdAt":"2026-01-01T23:40:00Z","active":true,"price":3}]}},
    "167602":{"players":{"0":[{"id":2,"createdAt":"2026-01-01T23:40:00Z","active":true,"price":2}]}},
    "167603":{"players":{"0":[{"id":3,"createdAt":"2026-01-01T23:40:00Z","active":true,"price":4}]}}
    }}}}}}}`
	for _, tc := range []struct {
		input    string
		complete bool
	}{
		{draw, true},
		{strings.Replace(draw, `"167602":`, `"missing":`, 1), false},
		{strings.Replace(draw, `"167601":`, `"178077":`, 1), false},
		{strings.Replace(draw, "23:40", "23:46", 1), false},
	} {
		var out, diag bytes.Buffer
		if execute([]string{"-since", "2026-01-01", "-game", "DOTA2"}, strings.NewReader(tc.input), &out, &diag) != 0 {
			t.Fatal(diag.String())
		}
		var row struct {
			First, Second int
			Prices        map[string]int `json:"market_prices"`
			Fresh         bool           `json:"fresh_market"`
		}
		if json.Unmarshal(out.Bytes(), &row) != nil || row.First != 1 || row.Second != 1 || row.Fresh != tc.complete {
			t.Fatal("invalid BO2 export")
		}
		if tc.complete && (row.Prices["1:1"] != 200 || row.Prices["2:0"] != 300 || row.Prices["0:2"] != 400) || !tc.complete && len(row.Prices) != 0 {
			t.Fatal("invalid draw market")
		}
	}
}
