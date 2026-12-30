//go:build integration

package postgres_test

import (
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
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM match_game_observation WHERE match_id=$1", m.ID.Value).Scan(&n); err != nil || n != want {
			t.Fatal("revisions", n, want, err)
		}
	}
	save(m, 2)
	games[0].DurationSeconds = 0
	save(m, 2)
	games[0].WinnerExternalID, games[1].WinnerExternalID = "game-a", "game-b"
	save(m, 4)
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
	save(m, 6)
	games = games[:1]
	save(m, 6)
}
