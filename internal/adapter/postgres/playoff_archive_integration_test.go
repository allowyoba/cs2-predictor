//go:build integration

package postgres_test

import (
	"context"
	"testing"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
)

type archiveFixture struct {
	refs   []competition.PlayoffReference
	before func()
}

func (a archiveFixture) ArchivedPlayoffs(_ context.Context, _ competition.GameCode, _ []string) ([]competition.PlayoffReference, error) {
	if a.before != nil {
		a.before()
	}
	return a.refs, nil
}

func TestBackfillPlayoffIdentityAndPreview(t *testing.T) {
	f, _ := playoffFixture(t)
	cat := pg.NewCompetitionRepository(f.pool)
	f.run("UPDATE tournament_event SET status='FINISHED',external_id='91'")
	f.run("UPDATE event_stage SET external_id='92'")
	f.run("UPDATE esport_match SET external_id=CASE WHEN id=(SELECT match_id FROM match_poll WHERE id=$1) THEN '93' ELSE '94' END,playoff_round='',playoff_slot=0", f.poll.Value)
	match := competition.PlayoffReference{Game: competition.GameCS2, Event: "91", Stage: "92", Match: "93", Round: competition.PlayoffRound{Code: "grand_final"}}
	other := match
	other.Match = "94"
	other.Round = competition.PlayoffRound{Code: "semifinal", Slot: 1}
	check := func(a archiveFixture, apply bool, n, ok int, updated int64) {
		t.Helper()
		report, err := cat.BackfillPlayoffs(f.ctx, a, apply)
		if err != nil || report.Candidates != n || report.Confirmed != ok || report.Updated != updated {
			t.Fatalf("report %+v: %v", report, err)
		}
	}
	archive := archiveFixture{refs: []competition.PlayoffReference{match, other}}
	check(archive, false, 2, 2, 0)
	wrong := match
	wrong.Event = "90"
	badStage := other
	badStage.Stage = "91"
	check(archiveFixture{refs: []competition.PlayoffReference{wrong, badStage}}, true, 2, 0, 0)
	archive.before = func() { f.run("UPDATE esport_match SET playoff_round='third_place' WHERE external_id='93'") }
	check(archive, true, 2, 2, 1)
	check(archiveFixture{}, true, 0, 0, 0)
	var valid int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM esport_match WHERE
  ((external_id='93' AND playoff_round='third_place' AND playoff_slot=0)
   OR (external_id='94' AND playoff_round='semifinal' AND playoff_slot=1))
 AND status='NOT_STARTED' AND first_score IS NULL AND second_score IS NULL`).Scan(&valid); err != nil || valid != 2 {
		t.Fatal("overwrote a score or verified round")
	}
}
