//go:build integration

package postgres_test

import (
	"encoding/json"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestGameObservationRevisionAndOrder(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	event, err := catalog.SaveEvent(ctx, competition.Event{ID: common.NewEventID(), Game: competition.GameDota2, Provider: "PANDASCORE", ExternalID: "game-event", Name: "Games", Status: competition.EventRunning})
	if err != nil {
		t.Fatal(err)
	}
	m.ID, m.EventID, m.ExternalID = common.NewMatchID(), event.ID, "game-match"
	m.FirstTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "game-a", Name: "A"}
	m.SecondTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "game-b", Name: "B"}
	start := time.Now().UTC().Add(-3 * time.Hour)
	m.Format, _ = competition.NewSeriesFormat(competition.FixedMaps, 2)
	m.Maps = nil
	m.ScheduledAt, m.Status, m.Score = &start, competition.MatchFinished, &competition.MatchScore{First: 1, Second: 1}
	m, err = catalog.SaveMatch(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	games := []competition.GameResult{{ExternalID: "21", WinnerExternalID: "game-b", DurationSeconds: 1850}, {ExternalID: "22", WinnerExternalID: "game-a"}}
	save := func(match competition.Match, want int) {
		t.Helper()
		if err := catalog.RecordGames(ctx, match, games); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM match_game_observation WHERE match_id=$1", match.ID.Value).Scan(&n); err != nil || n != want {
			t.Fatal("revisions", n, want, err)
		}
	}
	history := func(at time.Time, winner string) {
		t.Helper()
		upcoming := m
		upcoming.ID = common.NewMatchID()
		future := at.Add(time.Hour)
		upcoming.ScheduledAt = &future
		upcoming.Status = competition.MatchNotStarted
		upcoming.Score = nil
		raw, err := pg.NewAIPredictionRepository(pool).Context(ctx, upcoming, at)
		if err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Matches []struct {
				Maps []struct {
					Winner   string `json:"winner_team_id"`
					Duration int    `json:"duration_seconds"`
					First    *int   `json:"first_score"`
					Second   *int   `json:"second_score"`
				} `json:"maps"`
			} `json:"recent_matches"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil || len(payload.Matches) != 1 {
			t.Fatalf("history matches %d: %v", len(payload.Matches), err)
		}
		maps := payload.Matches[0].Maps
		if winner == "" {
			if len(maps) != 0 {
				t.Fatal("unconfirmed or future games exposed")
			}
			return
		}
		if len(maps) != 2 || maps[0].Winner != winner || maps[0].Duration != 1850 || maps[0].First != nil || maps[0].Second != nil {
			t.Fatal("wrong winner, duration or score fields")
		}
	}
	save(m, 2)
	var firstAt time.Time
	if err := pool.QueryRow(ctx, "SELECT min(observed_at) FROM match_game_observation WHERE match_id=$1", m.ID.Value).Scan(&firstAt); err != nil {
		t.Fatal(err)
	}
	history(firstAt, "")
	history(firstAt.Add(time.Microsecond), m.SecondTeam.ID.Value.String())
	games[1].ExternalID = "21"
	if m.ConfirmGames(games) {
		t.Fatal("duplicate external map ID")
	}
	save(m, 2)
	games[1].ExternalID = "22"

	games[0].DurationSeconds = 0
	save(m, 2)
	games[0].WinnerExternalID, games[1].WinnerExternalID = "game-a", "game-b"
	save(m, 4)
	history(firstAt.Add(time.Microsecond), m.SecondTeam.ID.Value.String())
	history(time.Now().Add(time.Minute), m.FirstTeam.ID.Value.String())
	var ok bool
	if err := pool.QueryRow(ctx, "SELECT winner_team_id=$2 AND duration_seconds=1850 FROM match_game_observation WHERE match_id=$1 AND position=1 AND revision=2", m.ID.Value, m.FirstTeam.ID.Value).Scan(&ok); err != nil || !ok {
		t.Fatal("incorrect winner or duration", err)
	}
	old := m
	m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
	m, err = catalog.SaveMatch(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	save(old, 4)
	history(time.Now().Add(time.Minute), "")
	save(m, 6)
	history(time.Now().Add(time.Minute), m.SecondTeam.ID.Value.String())
	games = games[:1]
	save(m, 6)
	history(time.Now().Add(time.Minute), m.SecondTeam.ID.Value.String())

	other := m
	other.ID, other.ExternalID = common.NewMatchID(), "second-meeting"
	otherStart := start.Add(-time.Hour)
	other.ScheduledAt = &otherStart
	other, err = catalog.SaveMatch(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	// The same participants and a repeated external game ID cannot identify a series.
	games = []competition.GameResult{{ExternalID: "21", WinnerExternalID: other.FirstTeam.ExternalID}, {ExternalID: "23", WinnerExternalID: other.SecondTeam.ExternalID}}
	save(other, 2)
	var inherited bool
	if err := pool.QueryRow(ctx, `SELECT bool_or(duration_seconds IS NOT NULL) FROM match_game_observation WHERE match_id=$1`, other.ID.Value).Scan(&inherited); err != nil || inherited {
		t.Fatal("duration crossed meetings", err)
	}
	games[0].ExternalID = "24"
	save(m, 8)
	if err := pool.QueryRow(ctx, `SELECT duration_seconds IS NOT NULL FROM match_game_observation WHERE match_id=$1 AND external_id='24'`, m.ID.Value).Scan(&inherited); err != nil || inherited {
		t.Fatal("duration crossed games", err)
	}

}
