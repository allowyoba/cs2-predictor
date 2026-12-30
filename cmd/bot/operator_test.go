package main

import (
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/platform/common"
)

func TestPollAuditWindow(t *testing.T) {
	const audit = "audit-prematch-features"
	const from, until = "2024-01-16", "2024-01-18"
	for _, tc := range []struct {
		command string
		args    []string
		game    competition.GameCode
		atPoll  bool
	}{
		{audit, []string{from, until}, competition.GameCS2, false},
		{audit, []string{from, until, "--at-poll"}, competition.GameCS2, true},
		{audit, []string{from, until, "DOTA2", "--at-poll"}, competition.GameDota2, true},
		{"audit-internal-odds", []string{from, until, "CS2"}, competition.GameCS2, false},
		{"export-odds-training", []string{from, until, "DOTA2"}, competition.GameDota2, false},
	} {
		w, err := parseOddsWindow(tc.command, tc.args)
		if err != nil || w.game != tc.game || w.atPoll != tc.atPoll || w.from.Format(time.DateOnly) != from || w.until.Format(time.DateOnly) != until {
			t.Fatal("wrong audit scope")
		}
		original := time.Date(2023, 1, 15, 23, 0, 0, 0, time.UTC)
		if !w.trainingStart(nil).Equal(original) {
			t.Fatal("changed standard training window")
		}
		earlier := time.Date(2024, 1, 12, 16, 30, 0, 0, time.UTC)
		polls := map[common.MatchID]oddsmodel.PollTime{
			common.NewMatchID(): {CreatedAt: earlier.Add(time.Hour)},
			common.NewMatchID(): {CreatedAt: earlier},
		}
		if !w.trainingStart(polls).Equal(time.Date(2023, 1, 12, 16, 0, 0, 0, time.UTC)) {
			t.Fatal("history shorter than one year at first poll")
		}
	}
}

func TestPollAuditRejectsInvalidWindowOrMode(t *testing.T) {
	const from, until = "2024-01-16", "2024-01-18"
	for _, cmd := range []string{"audit-internal-odds", "export-odds-training"} {
		if _, err := parseOddsWindow(cmd, []string{from, until, "--at-poll"}); err == nil {
			t.Fatal("poll mode leaked into another command")
		}
	}
	for _, args := range [][]string{
		nil, {"--at-poll"}, {until, from}, {from, from}, {from, "2026-01-01"},
		{from, until, "bad", "--at-poll"}, {from, until, "--at-poll", "CS2"},
		{from, until, "--at-poll", "--at-poll"},
	} {
		if _, err := parseOddsWindow("audit-prematch-features", args); err == nil {
			t.Fatal("accepted invalid audit arguments")
		}
	}
}

func TestObservedOnlyWindow(t *testing.T) {
	for _, cmd := range []string{"audit-internal-odds", "audit-prematch-features", "export-odds-training"} {
		args := []string{"2024-01-16", "2024-01-18", "DOTA2"}
		if cmd == "audit-prematch-features" {
			args = append(args, "--at-poll")
		}
		w, err := parseOddsWindow(cmd, append(args, "--observed-only"))
		if err != nil || !w.observedOnly || w.game != competition.GameDota2 || w.atPoll != (cmd == "audit-prematch-features") {
			t.Fatal("invalid observed window", err)
		}
	}
}
