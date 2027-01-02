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

func TestMapEvidenceByGameTimeAndCorrection(t *testing.T) {
	for _, game := range []competition.GameCode{competition.GameCS2, competition.GameDota2} {
		t.Run(string(game), func(t *testing.T) {
			pool, ctx, m := normalizationFixture(t)
			catalog := pg.NewCompetitionRepository(pool)
			ai := pg.NewAIPredictionRepository(pool)
			event, err := catalog.SaveEvent(ctx, competition.Event{ID: common.NewEventID(), Game: game, Provider: "PANDASCORE", ExternalID: "map-event", Name: "Maps", Status: competition.EventRunning})
			if err != nil {
				t.Fatal(err)
			}
			m.ID, m.EventID, m.ExternalID = common.NewMatchID(), event.ID, "map-match"
			m.FirstTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "map-a", Name: "A"}
			m.SecondTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "map-b", Name: "B"}
			start := time.Now().UTC().Add(-3 * time.Hour)
			m.ScheduledAt, m.Status, m.Score = &start, competition.MatchFinished, &competition.MatchScore{First: 2}
			maps := []competition.MapScore{{Position: 2, Name: "Dust2", First: 13, Second: 8}, {Position: 1, Name: "Nuke", First: 13, Second: 6}}
			m.Maps = maps
			save := func() {
				t.Helper()
				var err error
				m, err = catalog.SaveMatch(ctx, m)
				if err != nil {
					t.Fatal(err)
				}
			}
			forecast := func() (json.RawMessage, error) {
				at := time.Now().UTC().Add(time.Minute)
				future := at.Add(time.Hour)
				next := competition.Match{ID: common.NewMatchID(), EventID: m.EventID, FirstTeam: m.FirstTeam, SecondTeam: m.SecondTeam,
					Format: m.Format, ScheduledAt: &future, Status: competition.MatchNotStarted}
				return ai.Context(ctx, next, at)
			}
			check := func(want int) {
				t.Helper()
				loaded, err := catalog.FindMatch(ctx, m.ID)
				if err != nil || len(loaded.Maps) != want {
					t.Fatal("visible maps", want, err)
				}
				raw, err := forecast()
				if err != nil {
					t.Fatal(err)
				}
				var data struct {
					History []struct{ Maps []struct{ Position int } } `json:"recent_matches"`
				}
				if err := json.Unmarshal(raw, &data); err != nil || len(data.History) != 1 || len(data.History[0].Maps) != want {
					t.Fatal("incorrect AI evidence", err)
				}
				if want > 0 && data.History[0].Maps[0].Position != 1 {
					t.Fatal("map order")
				}
			}
			save()
			if game == competition.GameDota2 {
				check(0)
				return
			}
			m.Maps = []competition.MapScore{}
			save()
			check(2)
			if _, err := pool.Exec(ctx, "UPDATE match_map_score SET observed_at=now()+interval '1 hour' WHERE match_id=$1", m.ID.Value); err != nil {
				t.Fatal(err)
			}
			raw, err := forecast()
			var data struct {
				History []struct{ Maps []json.RawMessage } `json:"recent_matches"`
			}
			if err != nil || json.Unmarshal(raw, &data) != nil || len(data.History) != 1 || len(data.History[0].Maps) != 0 {
				t.Fatal("future map leaked", err)
			}
			m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
			save()
			check(0)
			var held int
			if err := pool.QueryRow(ctx, "SELECT count(*) FROM withdrawn_map_score WHERE match_id=$1", m.ID.Value).Scan(&held); err != nil || held != 2 {
				t.Fatal("lost prior evidence", err)
			}
			m.Maps = maps
			save()
			check(2)
			m.Maps = nil
			m.Score = &competition.MatchScore{Second: 2}
			save()
			check(0)
		})
	}
}
