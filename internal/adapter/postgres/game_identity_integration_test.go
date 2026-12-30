//go:build integration

package postgres_test

import (
	"testing"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestIdentityScopeAcrossDisciplines(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	roster := pg.NewRosterRepository(pool)
	event, err := catalog.SaveEvent(ctx, competition.Event{ID: common.NewEventID(), Game: competition.GameDota2, Provider: "PANDASCORE", ExternalID: "identity-event", Name: "Dota", Status: competition.EventRunning})
	if err != nil {
		t.Fatal(err)
	}
	other := m
	other.ID, other.EventID, other.ExternalID = common.NewMatchID(), event.ID, "identity-match"
	other.FirstTeam = &competition.Team{ID: m.FirstTeam.ID, ExternalID: "different", Name: "Other"}
	other.SecondTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "identity-b", Name: "B"}
	if _, err = catalog.SaveMatch(ctx, other); err == nil {
		t.Fatal("cross-game team UUID accepted")
	}
	a, err := roster.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "shared", competition.Player{Nickname: "CS"})
	if err != nil {
		t.Fatal(err)
	}
	if err := roster.ReplaceRoster(ctx, m.FirstTeam.ID, []competition.RosterMember{{Player: a}}); err != nil {
		t.Fatal(err)
	}
	// Until the unique keys are widened, conflicts must fail without merging records.
	other.FirstTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: m.FirstTeam.ExternalID, Name: m.FirstTeam.Name}
	if _, err = catalog.SaveMatch(ctx, other); err == nil {
		t.Fatal("merged teams across games")
	}
	if _, err = roster.SavePlayer(ctx, competition.GameDota2, "PANDASCORE", "shared", competition.Player{Nickname: "Dota"}); err == nil {
		t.Fatal("merged players across games")
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM player").Scan(&count); err != nil || count != 1 {
		t.Fatal("orphaned player", count, err)
	}
	b, err := roster.SavePlayer(ctx, competition.GameDota2, "PANDASCORE", "other", competition.Player{Nickname: "Dota"})
	if err != nil {
		t.Fatal(err)
	}
	if err := roster.ReplaceRoster(ctx, m.FirstTeam.ID, []competition.RosterMember{{Player: b}}); err == nil {
		t.Fatal("mixed roster")
	}
	members, err := roster.Roster(ctx, m.FirstTeam.ID)
	if err != nil || len(members) != 1 || members[0].Player.ID != a.ID || members[0].Player.Nickname != "CS" {
		t.Fatal("original roster mutated", err)
	}
}
