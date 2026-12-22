//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/platform/common"
	"github.com/prometheus/client_golang/prometheus"
)

func TestLiveRefreshLimitsScopeAndTracksBudget(t *testing.T) {
	pool, ctx, poll := pendingPollFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	now := time.Now().UTC().Truncate(time.Second)
	var id common.EventID
	if err := pool.QueryRow(ctx, `SELECT m.event_id FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.id=$1`, poll.Value).Scan(&id.Value); err != nil {
		t.Fatal(err)
	}
	ids := []common.EventID{id, common.NewEventID()}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(eligible, budget bool) {
		t.Helper()
		got, ok, err := catalog.LiveRefreshEvents(ctx, ids, now)
		if err != nil || ok != budget || eligible && (len(got) != 1 || got[0] != id) || !eligible && len(got) != 0 {
			t.Fatalf("eligibility=%v budget=%v size=%d err=%v", eligible, ok, len(got), err)
		}
	}
	run("UPDATE esport_match SET scheduled_at=$1,status='NOT_STARTED'", now.Add(5*time.Minute))
	assert(false, true)
	run("UPDATE match_poll SET telegram_message_id=42 WHERE id=$1", poll.Value)
	assert(true, true)
	run("UPDATE esport_match SET scheduled_at=$1", now.Add(5*time.Minute+time.Second))
	assert(false, true)
	run("UPDATE match_poll SET status='CLOSED'")
	run("UPDATE esport_match SET status='RUNNING',actual_started_at=$1", now.Add(-time.Hour))
	assert(true, true)
	run("UPDATE esport_match SET actual_started_at=$1", now.Add(-48*time.Hour))
	run("UPDATE tournament_event SET status='FINISHED'")
	assert(false, true)
	hot, err := catalog.MatchSyncActivity(ctx, ids, now.Add(90*time.Minute))
	if err != nil || hot[id] {
		t.Fatalf("stale live state bypassed cold cadence: %v", err)
	}
	run("UPDATE esport_match SET actual_started_at=$1", now.Add(-time.Hour))
	run(`INSERT INTO pandascore_request SELECT 'a',now(),false FROM generate_series(1,599)
 UNION ALL SELECT 'b',now(),false FROM generate_series(1,5)
 UNION ALL SELECT 'a',now(),true UNION ALL SELECT 'b',now(),true
 UNION ALL SELECT 'a',now()-interval '61 minutes',false`)
	assert(true, true)
	run("INSERT INTO pandascore_request VALUES('a',now(),false)")
	assert(false, false)
	run("UPDATE esport_match SET status='FINISHED',finished_at=$1,result_observed_at=$2,first_score=2,second_score=0", now.Add(-100*time.Second), now)
	run("INSERT INTO match_settlement(poll_id,result_hash,settled_at) VALUES($1,'done',$2)", poll.Value, now)
	reg := prometheus.NewRegistry()
	pg.NewStateSampler(reg, pool).Sample(ctx)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, f := range families {
		if f.GetName() == "bot_database_state" {
			for _, m := range f.Metric {
				values[m.Label[0].GetValue()] = m.GetGauge().GetValue()
			}
		}
	}
	for name, want := range map[string]float64{"pandascore_regular_peak_1h": 600, "pandascore_deadline_peak_1h": 1, "result_detection_samples_24h": 1, "result_detection_p95_seconds_24h": 100} {
		if values[name] != want {
			t.Fatalf("metric %s expected %v, got %v", name, want, values[name])
		}
	}
}
