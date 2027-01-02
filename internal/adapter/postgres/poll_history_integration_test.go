//go:build integration

package postgres_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestMatchFactsRespectHistoryWindowsAndPollOrder(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewCompetitionRepository(pool)
	now := time.Now().UTC()
	start := now.Add(2 * time.Hour)
	m.ScheduledAt = &start
	save := func(match competition.Match) {
		t.Helper()
		if _, err := repo.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
	}
	save(m)
	previousEvent, err := repo.SaveEvent(ctx, competition.Event{ID: common.NewEventID(), ExternalID: "older-cup", Name: "Older Cup", Game: competition.GameCS2, Provider: "PANDASCORE", Status: competition.EventFinished})
	if err != nil {
		t.Fatal(err)
	}
	facts := func(match competition.Match) competition.MatchFacts {
		t.Helper()
		f, err := repo.MatchFacts(ctx, &match)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	if facts(m) != (competition.MatchFacts{}) {
		t.Fatal("empty history")
	}
	a, b := m.FirstTeam, m.SecondTeam
	c := &competition.Team{ID: common.NewTeamID(), ExternalID: "norm-c", Name: "C"}
	add := func(key string, hours int, first, second *competition.Team, x, y int, event common.EventID) competition.Match {
		t.Helper()
		p := m
		p.ID, p.ExternalID = common.NewMatchID(), key
		p.EventID, p.FirstTeam, p.SecondTeam = event, first, second
		played := now.Add(-time.Duration(hours) * time.Hour)
		p.ScheduledAt, p.Status, p.Streams, p.Maps = &played, competition.MatchFinished, nil, nil
		p.Score = &competition.MatchScore{First: x, Second: y}
		if x == y {
			p.Format = competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2}
		}
		save(p)
		return p
	}
	// Previous meetings have their own window, independent of recent opponents.
	add("oldest", 100, a, b, 0, 2, previousEvent.ID)
	for i := 0; i < 9; i++ {
		add(fmt.Sprintf("pair-%d", i), 80+i, b, a, 1, 2, previousEvent.ID)
	}
	draw := add("draw", 24, b, a, 1, 1, m.EventID)
	for i := 1; i <= 11; i++ {
		add(fmt.Sprintf("side-%d", i), i, c, a, 2, 0, m.EventID)
	}
	want := competition.MatchFacts{
		FirstEventBalance:  competition.TeamBalance{Losses: 11, Draws: 1},
		SecondEventBalance: competition.TeamBalance{Draws: 1},
		FirstForm:          competition.TeamBalance{Losses: 10},
		SecondForm:         competition.TeamBalance{Losses: 9, Draws: 1},
		HeadToHead:         competition.TeamBalance{Wins: 9, Draws: 1},
	}
	if got := facts(m); got != want {
		t.Fatalf("history: %+v", got)
	}
	reversed := m
	reversed.FirstTeam, reversed.SecondTeam = b, a
	got := facts(reversed)
	if got.FirstForm != want.SecondForm || got.SecondForm != want.FirstForm || got.HeadToHead != want.SecondForm || got.FirstEventBalance != want.SecondEventBalance {
		t.Fatalf("reversed: %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil || strings.Contains(string(raw), "Form") || strings.Contains(string(raw), "HeadToHead") {
		t.Fatal("event record changed shape")
	}
	// A new local correction must be reflected on the next read.
	draw.Score = &competition.MatchScore{First: 2}
	save(draw)
	got = facts(m)
	if got.HeadToHead != (competition.TeamBalance{Wins: 9, Losses: 1}) || got.FirstEventBalance.Losses != 12 || got.SecondForm.Wins != 1 {
		t.Fatalf("correction: %+v", got)
	}
}

func TestMatchFactsOmitUnavailableResults(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewCompetitionRepository(pool)
	now := time.Now().UTC()
	start := now.Add(time.Hour)
	m.ScheduledAt = &start
	save := func(p competition.Match) {
		t.Helper()
		if _, err := repo.SaveMatch(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	save(m)
	past := now.Add(-time.Hour)
	future := now.Add(30 * time.Minute)
	history := m
	history.ScheduledAt, history.Streams, history.Maps = &past, nil, nil
	history.Status = competition.MatchFinished
	history.Score = &competition.MatchScore{First: 2}
	for _, key := range []string{"future", "unfinished", "missing", "cancelled", "technical", "invalid", "observed", "other-game", "early-start"} {
		p := history
		p.ExternalID, p.ID = key, common.NewMatchID()
		switch key {
		case "future":
			p.ScheduledAt = &future
		case "unfinished":
			p.FinishedAt = &future
		case "missing":
			p.Score = nil
		case "cancelled":
			p.Status = competition.MatchCancelled
		case "technical":
			p.Status = competition.MatchForfeit
		case "invalid":
			p.Score = &competition.MatchScore{First: 1}
		case "early-start":
			p.ActualStartedAt = &future
		}
		save(p)
		if key == "observed" {
			if _, err := pool.Exec(ctx, "UPDATE esport_match SET result_observed_at=$2 WHERE id=$1", p.ID.Value, future); err != nil {
				t.Fatal(err)
			}
		}
		if key == "other-game" {
			other, err := repo.SaveEvent(ctx, competition.Event{ID: common.NewEventID(), ExternalID: "another-game", Name: "Cup", Game: competition.GameDota2, Provider: "PANDASCORE", Status: competition.EventFinished})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, "UPDATE esport_match SET event_id=$2 WHERE id=$1", p.ID.Value, other.ID.Value); err != nil {
				t.Fatal(err)
			}
		}
	}
	checkEmpty := func() {
		t.Helper()
		got, err := repo.MatchFacts(ctx, &m)
		if err != nil || got != (competition.MatchFacts{}) {
			t.Fatalf("ineligible match: %+v %v", got, err)
		}
	}
	checkEmpty()
	checkAI := func(at time.Time, want int) {
		t.Helper()
		raw, err := pg.NewAIPredictionRepository(pool).Context(ctx, m, at)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			History []json.RawMessage      `json:"recent_matches"`
			Facts   competition.MatchFacts `json:"event_record"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if len(result.History) != want || result.Facts.FirstEventBalance.Wins != want {
			t.Fatalf("recent=%d event wins=%d want %d", len(result.History), result.Facts.FirstEventBalance.Wins, want)
		}
	}
	checkAI(now.Add(time.Minute), 0)
	history.ID, history.ExternalID = common.NewMatchID(), "late-result"
	save(history)
	var received time.Time
	if err := pool.QueryRow(ctx, "SELECT result_observed_at FROM esport_match WHERE id=$1", history.ID.Value).Scan(&received); err != nil {
		t.Fatal(err)
	}
	checkAI(received, 0)
	checkAI(received.Add(time.Minute), 1)
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET result_observed_at=NULL WHERE id=$1", history.ID.Value); err != nil {
		t.Fatal(err)
	}
	checkAI(received.Add(time.Minute), 0)
	started := now.Add(-5 * time.Minute)
	m.ActualStartedAt = &started
	save(m)
	checkEmpty()
}
