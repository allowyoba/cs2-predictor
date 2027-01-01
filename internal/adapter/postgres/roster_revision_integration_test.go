//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestDeclaredRosterRevisions(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewRosterRepository(pool)
	for _, game := range []competition.GameCode{competition.GameCS2, competition.GameDota2} {
		team := m.FirstTeam.ID
		if game == competition.GameDota2 {
			team = common.NewTeamID()
			if _, err := pool.Exec(ctx, `INSERT INTO team(id,game_id,provider_id,external_id,name)
 SELECT $1,g.id,t.provider_id,'dota-revision',t.name FROM team t CROSS JOIN game g WHERE t.id=$2 AND g.code='DOTA2'`, team.Value, m.FirstTeam.ID.Value); err != nil {
				t.Fatal(err)
			}
		}
		player := func(name string) competition.RosterMember {
			p, err := repo.SavePlayer(ctx, game, "PANDASCORE", name, competition.Player{Nickname: name})
			if err != nil {
				t.Fatal(err)
			}
			return competition.RosterMember{Player: p}
		}
		a, b := player("one"), player("two")
		save := func(members ...competition.RosterMember) {
			t.Helper()
			if err := repo.ReplaceRoster(ctx, team, members); err != nil {
				t.Fatal(err)
			}
		}
		before := func(at time.Time) *competition.RosterRevision {
			t.Helper()
			rev, err := repo.DeclaredRosterBefore(ctx, team, at)
			if err != nil {
				t.Fatal(err)
			}
			return rev
		}
		future := time.Now().Add(time.Hour)
		save(a, b)
		first := before(future)
		if first == nil || len(first.Players) != 2 || first.Source != "PANDASCORE" || before(first.ObservedAt) != nil {
			t.Fatal("initial observation or cutoff")
		}
		save(b, a)
		save(a)
		second := before(future)
		if second == nil || len(second.Players) != 1 || second.Players[0] != a.Player.ID {
			t.Fatal("replacement")
		}
		previous := before(second.ObservedAt)
		if previous == nil || !previous.ObservedAt.Equal(first.ObservedAt) {
			t.Fatal("reorder created revision")
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = repo.ReplaceRoster(pg.WithTx(ctx, tx), team, []competition.RosterMember{b}); err != nil {
			t.Fatal(err)
		}
		if err = tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if got := before(future); got == nil || !got.ObservedAt.Equal(second.ObservedAt) {
			t.Fatal("uncommitted revision")
		}
		save()
		save()
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM roster_revision WHERE team_id=$1", team.Value).Scan(&n); err != nil || n != 3 {
			t.Fatalf("revision count %d: %v", n, err)
		}
		if got := before(future); got == nil || len(got.Players) != 0 {
			t.Fatal("explicit empty roster")
		}
	}
}

func TestProviderRosterReductionRequiresIndependentConfirmation(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	team := m.FirstTeam.ID
	player := func(name string) competition.RosterMember {
		p, err := pg.NewRosterRepository(pool).SavePlayer(ctx, competition.GameCS2, "PANDASCORE", name, competition.Player{Nickname: name})
		if err != nil {
			t.Fatal(err)
		}
		return competition.RosterMember{Player: p}
	}
	a, b, c := player("a"), player("b"), player("c")
	observe := func(want bool, members ...competition.RosterMember) {
		t.Helper()
		applied, err := pg.NewRosterRepository(pool).ObserveProviderRoster(ctx, team, members)
		if err != nil || applied != want {
			t.Fatalf("applied=%v want=%v err=%v", applied, want, err)
		}
	}
	age := func(interval string) {
		t.Helper()
		if _, err := pool.Exec(ctx, "UPDATE pending_roster_member SET observed_at=now()-$2::interval WHERE team_id=$1", team.Value, interval); err != nil {
			t.Fatal(err)
		}
	}
	assertState := func(current, pending, revisions int) {
		t.Helper()
		var n, p, r int
		err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM team_roster WHERE team_id=$1),
 (SELECT count(*) FROM pending_roster_member WHERE team_id=$1),
 (SELECT count(*) FROM roster_revision WHERE team_id=$1)`, team.Value).Scan(&n, &p, &r)
		if err != nil || n != current || p != pending || r != revisions {
			t.Fatalf("state=%d/%d/%d err=%v", n, p, r, err)
		}
	}
	observe(true, a, b, c)
	observe(false, a, b)
	observe(false, b, a)
	assertState(3, 2, 1)
	age("2 minutes")
	observe(true, b, a, c)
	assertState(3, 0, 1)
	observe(false, a, b)
	age("2 minutes")
	observe(false, a, c)
	age("25 hours")
	observe(false, c, a)
	assertState(3, 2, 1)
	age("2 minutes")
	observe(true, a, c)
	assertState(2, 0, 2)
	observe(false)
	observe(false, c)
	if err := pg.NewRosterRepository(pool).ReplaceRoster(ctx, team, nil); err != nil {
		t.Fatal(err)
	}
	assertState(0, 0, 3)
}
