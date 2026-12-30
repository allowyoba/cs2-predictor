//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/platform/common"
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
	run(`INSERT INTO pandascore_request SELECT 'a',now(),false FROM generate_series(1,594)
 UNION ALL SELECT 'b',now(),false FROM generate_series(1,5)
 UNION ALL SELECT 'a',now(),true UNION ALL SELECT 'b',now(),true
 UNION ALL SELECT 'a',now()-interval '61 minutes',false`)
	assert(true, true)
	run("UPDATE pandascore_request SET remaining=298 WHERE reservation=(SELECT max(reservation) FROM pandascore_request WHERE requested_at>now()-interval '1 hour')")
	assert(false, false)
	run("UPDATE pandascore_request SET remaining=NULL")
	run("INSERT INTO pandascore_request VALUES('a',now(),false)")
	assert(false, false)
	run("UPDATE esport_match SET status='FINISHED',finished_at=$1,result_observed_at=$2,first_score=2,second_score=0", now.Add(-100*time.Second), now)
	run("INSERT INTO match_settlement(poll_id,result_hash,settled_at) VALUES($1,'done',$2)", poll.Value, now)
	run(`INSERT INTO provider_request_budget(provider,day,attempts)
 SELECT provider,(now() AT TIME ZONE 'UTC')::date-age,attempts FROM (VALUES
 ('PANDASCORE_REGULAR',0,713),('PANDASCORE_DEADLINE',0,7),
 ('PANDASCORE_REGULAR',1,814),('PANDASCORE_DEADLINE',1,12),
 ('PANDASCORE_REGULAR',2,901),('ODDSPAPI',0,4)
 ) v(provider,age,attempts)`)
	reg := prometheus.NewRegistry()
	sampler := pg.NewStateSampler(reg, pool)
	sample := func() map[string]float64 {
		t.Helper()
		sampler.Sample(ctx)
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
		return values
	}
	values := sample()
	for name, want := range map[string]float64{
		"pandascore_regular_peak_1h": 600, "pandascore_deadline_peak_1h": 2, "pandascore_observed_remaining_1h": -1,
		"pandascore_regular_reserved_today": 713, "pandascore_deadline_reserved_today": 7,
		"pandascore_regular_reserved_yesterday": 814, "pandascore_deadline_reserved_yesterday": 12,
		"odds_requests_today": 4, "result_detection_samples_24h": 1, "result_detection_p95_seconds_24h": 100,
	} {
		if got, ok := values[name]; !ok || got != want {
			t.Fatalf("metric %s expected %v, got %v", name, want, values[name])
		}
	}
	run("UPDATE match_settlement SET settled_at=$1", now.Add(-time.Second))
	if got := sample(); got["result_detection_samples_24h"] != 0 || got["result_detection_p95_seconds_24h"] != 0 {
		t.Fatal("invalid result observation after settlement")
	}
	run("UPDATE match_settlement SET settled_at=$1", now.Add(time.Hour))
	run("UPDATE esport_match SET result_observed_at=$1", now.Add(time.Minute))
	if sample()["result_detection_samples_24h"] != 0 {
		t.Fatal("invalid result observation in future")
	}
	run("DELETE FROM provider_request_budget WHERE provider IN ('PANDASCORE_REGULAR','PANDASCORE_DEADLINE')")
	values = sample()
	for _, name := range []string{
		"pandascore_regular_reserved_today", "pandascore_deadline_reserved_today",
		"pandascore_regular_reserved_yesterday", "pandascore_deadline_reserved_yesterday",
	} {
		if got, ok := values[name]; !ok || got != 0 {
			t.Fatalf("empty budget: %s=%v present=%v", name, got, ok)
		}
	}
}

// A provider can finish a tournament before both sides of the last score arrive.
func TestRecentPublishedFinishWaitsForBothScores(t *testing.T) {
	pool, ctx, poll := pendingPollFixture(t)
	repo := pg.NewCompetitionRepository(pool)
	now := time.Now().UTC().Truncate(time.Second)
	var event common.EventID
	if err := pool.QueryRow(ctx, "SELECT m.event_id FROM esport_match m JOIN match_poll p ON p.match_id=m.id WHERE p.id=$1", poll.Value).Scan(&event.Value); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	ids := []common.EventID{event, common.NewEventID()}
	check := func(stage string, fast, regular bool) {
		t.Helper()
		got, capacity, err := repo.LiveRefreshEvents(ctx, ids, now)
		if err != nil || !capacity || fast && (len(got) != 1 || got[0] != event) || !fast && len(got) != 0 {
			t.Errorf("%s: extra pass selection=%d capacity=%v error=%v", stage, len(got), capacity, err != nil)
		}
		hot, err := repo.MatchSyncActivity(ctx, ids, now.Add(90*time.Minute))
		if err != nil || hot[event] != regular || hot[ids[1]] {
			t.Errorf("%s: regular pass selection=%v error=%v", stage, hot[event], err != nil)
		}
	}
	exec("UPDATE tournament_event SET status='FINISHED',match_snapshot_incomplete=false")
	exec("UPDATE esport_match SET status='FINISHED',finished_at=$1,first_score=NULL,second_score=NULL", now.Add(-time.Minute))
	check("unpublished", false, false)
	exec("UPDATE match_poll SET telegram_message_id=42,status='CLOSED' WHERE id=$1", poll.Value)
	check("awaiting score", true, true)
	exec("UPDATE esport_match SET finished_at=$1", now.Add(-15*time.Minute))
	check("fast check boundary", true, true)
	exec("UPDATE esport_match SET finished_at=$1", now.Add(-15*time.Minute-time.Second))
	check("regular cadence", false, true)
	exec("UPDATE esport_match SET finished_at=$1", now.Add(-31*time.Minute))
	check("old result", false, false)
	exec("UPDATE esport_match SET finished_at=NULL,updated_at=$1", now.Add(-time.Minute))
	check("end time missing", true, true)
	exec("UPDATE esport_match SET updated_at=$1", now.Add(-time.Hour))
	check("stale row without end time", false, false)
	exec("UPDATE esport_match SET finished_at=$1", now.Add(-time.Minute))
	exec("UPDATE match_poll SET status='CANCELLED' WHERE id=$1", poll.Value)
	check("cancelled poll", false, false)
	exec("UPDATE match_poll SET status='OPEN' WHERE id=$1", poll.Value)
	check("open poll", true, true)
	exec("UPDATE esport_match SET status='FORFEIT'")
	check("forfeit", false, false)
	exec("UPDATE esport_match SET status='FINISHED',first_score=2,second_score=0")
	check("complete", false, false)
	exec("UPDATE esport_match SET first_score=NULL,second_score=NULL")
	check("score withdrawn before settlement", true, true)
	exec("INSERT INTO pandascore_request SELECT 'full',now(),false FROM generate_series(1,600)")
	if got, capacity, err := repo.LiveRefreshEvents(ctx, ids, now); err != nil || capacity || len(got) > 0 {
		t.Fatal("extra pass ignored provider budget")
	}
	if hot, err := repo.MatchSyncActivity(ctx, ids, now.Add(90*time.Minute)); err != nil || !hot[event] {
		t.Fatal("budget paused regular check")
	}
	exec("DELETE FROM pandascore_request WHERE token_hash='full'")
	exec("INSERT INTO match_settlement(poll_id,result_hash,settled_at) VALUES($1,'done',$2)", poll.Value, now)
	check("already settled", false, false)
}

func TestMatchSyncScopeAfterLastUnsubscribe(t *testing.T) {
	pool, ctx, poll := pendingPollFixture(t)
	repo := pg.NewSubscriptionRepository(pool)
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(active, tracked int) {
		t.Helper()
		ids, err := repo.ActiveEventIDs(ctx)
		if err != nil || len(ids) != active {
			t.Fatalf("subscriptions=%d err=%v", len(ids), err)
		}
		syncIDs, err := repo.MatchSyncEventIDs(ctx)
		if err != nil || len(syncIDs) != tracked {
			t.Fatalf("sync=%d err=%v", len(syncIDs), err)
		}
	}
	assert(0, 0)
	run("UPDATE match_poll SET telegram_message_id=42 WHERE id=$1", poll.Value)
	assert(0, 1)
	run("INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) SELECT -883,id,now(),true FROM tournament_event")
	assert(1, 1)
	run("UPDATE event_subscription SET active=false")
	run("UPDATE match_poll SET status='CLOSED'")
	assert(0, 1)
	run("UPDATE telegram_chat SET active=false")
	assert(0, 0)
	run("UPDATE telegram_chat SET active=true")
	run("UPDATE match_poll SET closes_at=now()-interval '8 days'")
	assert(0, 0)
	run("UPDATE match_poll SET closes_at=now()")
	run("UPDATE esport_match SET status='CANCELLED'")
	assert(0, 0)
	run("UPDATE esport_match SET status='FINISHED',finished_at=now()")
	assert(0, 1)
	run("UPDATE esport_match SET first_score=2,second_score=0")
	assert(0, 0)
	run("UPDATE esport_match SET status='RUNNING',first_score=NULL,second_score=NULL,finished_at=NULL")
	assert(0, 1)
	run("INSERT INTO match_settlement(poll_id,result_hash,settled_at) VALUES($1,'done',now())", poll.Value)
	assert(0, 0)
}
