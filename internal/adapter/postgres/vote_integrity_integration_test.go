//go:build integration

package postgres_test

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
)

func TestVoteIntegrityAndIdempotentRestore(t *testing.T) {
	pool, ctx, poll := pendingPollFixture(t)
	reg := prometheus.NewRegistry()
	sampler := pg.NewStateSampler(reg, pool)
	cutoff := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	run := func(stmt string, params ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, stmt, params...); err != nil {
			t.Fatal(err)
		}
	}
	run(`UPDATE match_poll SET first_team_id=(SELECT team_id FROM match_team WHERE match_id=match_poll.match_id AND position=2),
        second_team_id=(SELECT team_id FROM match_team WHERE match_id=match_poll.match_id AND position=1),
        status='CLOSED',bot_managed_deadline=true,closes_at=$2::timestamptz+interval '1 hour' WHERE id=$1`, poll.Value, cutoff)
	run(`UPDATE esport_match SET status='FINISHED',first_score=0,second_score=2,actual_started_at=$2
          WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)`, poll.Value, cutoff)
	run(`INSERT INTO match_settlement(poll_id,result_hash,settled_at,exact_points)VALUES($1,'done',now(),2)`, poll.Value)
	run(`INSERT INTO poll_option(poll_id,option_index,first_score,second_score) VALUES($1,1,1,2)`, poll.Value)
	run(`INSERT INTO prediction_vote_revision(poll_id,user_id,option_index,recorded_at) VALUES
	 ($1,101,0,$2),($1,102,0,$2),($1,102,1,$2),($1,103,0,$2),($1,103,NULL,$4),
	 ($1,101,NULL,$3),($1,103,1,$3)`, poll.Value, cutoff.Add(-time.Minute), cutoff, cutoff.Add(-2*time.Minute))
	run(`INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) VALUES($1,102,1,'EXACT_SCORE',now())`, poll.Value)
	run(`UPDATE early_telegram_vote SET received_at=now()-interval '6 minutes'`)
	check := func(expected, missing, mismatch, incorrect, stuck int) {
		t.Helper()
		sampler.Sample(ctx)
		health, ok := sampler.DeliveryHealth()
		if !ok || health.Votes != expected || health.MissingVotes != missing || health.MismatchedVotes != mismatch ||
			health.AwardErrors != incorrect || health.StuckVotes != stuck {
			t.Fatalf("unexpected vote health %+v", health)
		}
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]int{"vote_expected_30d": expected, "vote_missing_30d": missing, "vote_mismatch_30d": mismatch,
			"award_inconsistent_30d": incorrect, "early_vote_overdue": stuck}
		for _, f := range families {
			if f.GetName() != "bot_database_state" {
				continue
			}
			for _, m := range f.Metric {
				for _, label := range m.Label {
					key := label.GetValue()
					if n, found := want[key]; found && label.GetName() == "state" {
						if m.GetGauge().GetValue() != float64(n) {
							t.Fatalf("invalid count for %s", key)
						}
						delete(want, key)
					}
				}
			}
		}
		if len(want) > 0 {
			t.Fatal("missing vote metrics")
		}
	}
	check(0, 0, 0, 0, 1)
	run("DELETE FROM early_telegram_vote")
	check(2, 1, 1, 1, 0)
	run("UPDATE match_settlement SET needs_vote_recount=true")
	check(0, 0, 0, 0, 0)
	run("UPDATE match_settlement SET needs_vote_recount=false")
	run("INSERT INTO pending_match_settlement(match_id) SELECT match_id FROM match_poll WHERE id=$1 ON CONFLICT DO NOTHING", poll.Value)
	check(0, 0, 0, 0, 0)
	run("DELETE FROM pending_match_settlement")
	check(2, 1, 1, 1, 0)
	restore := func() string {
		t.Helper()
		if err := pg.NewPredictionRepository(pool).RestoreVotesAtCutoff(ctx, poll, cutoff); err != nil {
			t.Fatal(err)
		}
		var versions string
		if err := pool.QueryRow(ctx, `SELECT string_agg(xmin::text,',' ORDER BY user_id) FROM prediction_vote WHERE poll_id=$1`, poll.Value).Scan(&versions); err != nil {
			t.Fatal(err)
		}
		return versions
	}
	first := restore()
	check(2, 0, 0, 2, 0)
	run("DELETE FROM score_award WHERE poll_id=$1", poll.Value)
	check(2, 0, 0, 1, 0)
	run("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) VALUES($1,101,2,'EXACT_SCORE',now())", poll.Value)
	check(2, 0, 0, 0, 0)
	run("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) VALUES($1,102,1,'OUTCOME',now())", poll.Value)
	check(2, 0, 0, 1, 0)
	run("DELETE FROM score_award WHERE poll_id=$1 AND user_id=102", poll.Value)
	run("UPDATE poll_option SET first_score=2,second_score=1 WHERE poll_id=$1 AND option_index=1", poll.Value)
	check(2, 0, 0, 1, 0)
	run("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) VALUES($1,102,2,'OUTCOME',now())", poll.Value)
	check(2, 0, 0, 1, 0)
	run("UPDATE score_award SET points=1 WHERE poll_id=$1 AND user_id=102", poll.Value)
	check(2, 0, 0, 0, 0)
	run("UPDATE match_poll SET points_mode='exact' WHERE id=$1", poll.Value)
	check(2, 0, 0, 1, 0)
	run("UPDATE score_award SET points=0 WHERE poll_id=$1 AND user_id=102", poll.Value)
	check(2, 0, 0, 0, 0)
	run("UPDATE match_poll SET points_mode='series' WHERE id=$1", poll.Value)
	run("UPDATE match_settlement SET exact_points=3 WHERE poll_id=$1", poll.Value)
	check(2, 0, 0, 2, 0)
	run("UPDATE score_award SET points=CASE WHEN user_id=101 THEN 3 ELSE 1 END WHERE poll_id=$1", poll.Value)
	check(2, 0, 0, 0, 0)
	run("UPDATE match_poll SET points_mode='distance' WHERE id=$1", poll.Value)
	run("UPDATE match_settlement SET exact_points=2 WHERE poll_id=$1", poll.Value)
	run("UPDATE score_award SET points=2 WHERE poll_id=$1 AND user_id=101", poll.Value)
	check(2, 0, 0, 0, 0)
	if restore() != first {
		t.Fatal("replay rewrote unchanged votes")
	}
	run(`INSERT INTO telegram_user(id,display_name) SELECT u,'Voter ' || u FROM generate_series(201,208) u`)
	run(`INSERT INTO prediction_vote_revision(poll_id,user_id,option_index,recorded_at)
	 SELECT $1,u,0,$2 FROM generate_series(201,208) u`, poll.Value, cutoff.Add(-time.Minute))
	restore()
	check(10, 0, 0, 8, 0)
	run(`INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at)
	 SELECT $1,u,CASE WHEN u<=203 THEN 1 ELSE 2 END,
	        CASE WHEN u=204 THEN 'OUTCOME' ELSE 'EXACT_SCORE' END,now()
	 FROM generate_series(201,206) u`, poll.Value)
	check(10, 0, 0, 6, 0)
	run("UPDATE score_award SET points=2,kind='EXACT_SCORE' WHERE poll_id=$1 AND user_id BETWEEN 201 AND 204", poll.Value)
	check(10, 0, 0, 2, 0)
	run("UPDATE match_settlement SET settled_at=now()-interval '31 days'")
	check(0, 0, 0, 0, 0)
}
