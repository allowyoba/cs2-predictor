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

	other.FirstTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: m.FirstTeam.ExternalID, Name: m.FirstTeam.Name}
	other, err = catalog.SaveMatch(ctx, other)
	if err != nil || other.FirstTeam.ID == m.FirstTeam.ID {
		t.Fatal("shared team", err)
	}
	b, err := roster.SavePlayer(ctx, competition.GameDota2, "PANDASCORE", "shared", competition.Player{Nickname: "Dota"})
	if err != nil || b.ID == a.ID {
		t.Fatal("shared player", err)
	}
	for _, p := range []competition.Player{a, b} {
		got, err := roster.SavePlayer(ctx, p.Game, "PANDASCORE", "shared", p)
		if err != nil || got.ID != p.ID {
			t.Fatal("unstable player", err)
		}
		if ok, err := roster.SavePlayerIdentity(ctx, p.ID, "secondary", "same", "name", "exact_id"); err != nil || !ok {
			t.Fatal("secondary identity", err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE player_identity SET game_id=(SELECT game_id FROM player WHERE id=$2) WHERE player_id=$1`, a.ID.Value, b.ID.Value); err == nil {
		t.Fatal("invalid game association")
	}
	if err := roster.ReplaceRoster(ctx, m.FirstTeam.ID, []competition.RosterMember{{Player: b}}); err == nil {
		t.Fatal("mixed roster")
	}
	members, err := roster.Roster(ctx, m.FirstTeam.ID)
	if err != nil || len(members) != 1 || members[0].Player.ID != a.ID || members[0].Player.Nickname != "CS" {
		t.Fatal("original roster mutated", err)
	}
}

func TestGameIdentityMigrationPopulatedAndRollback(t *testing.T) {
	pool, ctx := newTestPool(t)
	t.Cleanup(func() {
		if err := pg.Migrate(ctx, sharedDSN); err != nil {
			t.Error(err)
		}
	})
	if err := pg.MigrateDownTo(ctx, sharedDSN, 169); err != nil {
		t.Fatal(err)
	}
	legacy := func(source string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO player_identity(player_id,source,external_id,external_name,confidence)
 SELECT id,$1,'external','name','exact_id' FROM player WHERE nickname='fixture'`, source)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO player(id,game_id,nickname) SELECT gen_random_uuid(),id,'fixture' FROM game WHERE code='DOTA2'`); err != nil {
		t.Fatal(err)
	}
	legacy("before")
	if err := pg.Migrate(ctx, sharedDSN); err != nil {
		t.Fatal(err)
	}
	legacy("rollback")
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM player_identity i JOIN game g ON g.id=i.game_id WHERE g.code='DOTA2'`).Scan(&count); err != nil || count != 2 {
		t.Fatal("backfill or legacy insert", err, count)
	}
	if _, err := pool.Exec(ctx, `UPDATE player_identity SET game_id=(SELECT id FROM game WHERE code='CS2')`); err == nil {
		t.Fatal("mismatched player FK")
	}
	if err := pg.MigrateDownTo(ctx, sharedDSN, 169); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM player_identity`).Scan(&count); err != nil || count != 2 {
		t.Fatal("lost identities", err, count)
	}
}
