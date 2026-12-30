//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestResultObservationRevisions(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	odds := pg.NewOddsRepository(pool)
	event, err := catalog.SaveEvent(ctx, competition.Event{ID: common.NewEventID(), Game: competition.GameDota2, Provider: "PANDASCORE", ExternalID: "dota-obs", Name: "Dota", Status: competition.EventRunning})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-3 * time.Hour)
	finish := start.Add(2 * time.Hour)
	m.ID, m.EventID, m.ExternalID = common.NewMatchID(), event.ID, "dota-observation"
	m.FirstTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "dota-a", Name: "A"}
	m.SecondTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "dota-b", Name: "B"}
	m.Format, _ = competition.NewSeriesFormat(competition.FixedMaps, 2)
	m.Status, m.ScheduledAt, m.FinishedAt = competition.MatchFinished, &start, &finish
	m.Score = &competition.MatchScore{First: 1, Second: 1}
	// A legacy numeric row must never turn Dota kills into a map winner.
	m.Maps = []competition.MapScore{{Position: 1, Name: "legacy", First: 12, Second: 20}}
	save := func() {
		t.Helper()
		var err error
		m, err = catalog.SaveMatch(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(revisions int) time.Time {
		t.Helper()
		var total int
		var last time.Time
		if err := pool.QueryRow(ctx, `SELECT count(*),max(observed_at) FROM match_result_observation o
 JOIN game g ON g.id=o.game_id WHERE match_id=$1 AND g.code='DOTA2'`, m.ID.Value).Scan(&total, &last); err != nil || total != revisions {
			t.Fatal("revision count", total, err)
		}
		return last
	}
	history := func(until time.Time, want int) {
		t.Helper()
		rows, err := odds.ObservedModelHistory(ctx, competition.GameDota2, start.Add(-time.Hour), until, false)
		if err != nil || len(rows) != want {
			t.Fatal("strict history", len(rows), err)
		}
		if want > 0 && (rows[0].Final != *m.Score || len(rows[0].Maps) != 0 || rows[0].First != m.FirstTeam.ID) {
			t.Fatal("incorrect Dota history")
		}
	}
	save()
	first := check(1)
	if !first.After(finish) {
		t.Fatal("inferred observation from match clock")
	}
	save()
	if !check(1).Equal(first) {
		t.Fatal("duplicate observation")
	}
	history(first, 0)
	history(first.Add(time.Second), 1)
	m.Score = &competition.MatchScore{First: 2}
	save()
	second := check(2)
	history(first.Add(time.Microsecond), 0)
	history(second.Add(time.Second), 1)
	m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
	save()
	check(3)
	m.Status, m.Score = competition.MatchRunning, nil
	save()
	check(4)
	history(time.Now().Add(time.Hour), 0)
	m.Status, m.Score = competition.MatchFinished, &competition.MatchScore{Second: 2}
	abort := errors.New("rollback")
	if err := pg.RunInTx(ctx, pool, func(tx context.Context) error {
		if _, err := catalog.SaveMatch(tx, m); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	check(4)
	save()
	check(5)
	var valid bool
	if err := pool.QueryRow(ctx, `SELECT array_agg(revision ORDER BY revision)=ARRAY[1,2,3,4,5]::bigint[]
 AND bool_or(revision=1 AND observed_at=$2 AND first_score=1 AND second_score=1)
 AND bool_or(revision=4 AND first_score IS NULL AND second_score IS NULL)
 FROM match_result_observation WHERE match_id=$1`, m.ID.Value, first).Scan(&valid); err != nil || !valid {
		t.Fatal("revision history", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET result_observed_at=NULL WHERE id=$1", m.ID.Value); err != nil {
		t.Fatal(err)
	}
	history(time.Now().Add(time.Hour), 0)
}
