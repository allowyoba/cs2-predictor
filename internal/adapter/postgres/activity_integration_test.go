//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/prometheus/client_golang/prometheus"
)

func TestActivityCohortsAndOptOuts(t *testing.T) {
	pool, ctx, poll := pendingPollFixture(t)
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	reg := prometheus.NewRegistry()
	sampler := pg.NewActivitySampler(reg, pool, common.FixedClock(now))
	if _, ok := sampler.Activity(); ok {
		t.Fatal("empty cache reported as valid")
	}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("INSERT INTO telegram_user(id,display_name) VALUES(104,'New'),(105,'No vote')")
	run("UPDATE match_poll SET closes_at=$1 WHERE id=$2", now.Add(time.Hour), poll.Value)
	run("DELETE FROM early_telegram_vote")
	run("DELETE FROM prediction_vote WHERE poll_id=$1", poll.Value)
	run(`UPDATE prediction_vote SET voted_at=$1::timestamptz-(CASE user_id WHEN 101 THEN 3 WHEN 102 THEN 9 ELSE 31 END)*interval '1 day'`, now)
	run(`INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at)
 SELECT $1,id,0,$2::timestamptz-days*interval '1 day' FROM (VALUES(101,2),(102,2),(103,1),(104,0)) AS votes(id,days)`, poll.Value, now)
	run(`INSERT INTO match_settlement(poll_id,result_hash,settled_at) SELECT id,'done',$2 FROM match_poll WHERE id<>$1`, poll.Value, now)
	run(`INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,published_at)
 SELECT gen_random_uuid(),'poll',$1,'telegram.poll-reminder',jsonb_build_object('userId',u),$2::timestamptz-interval '10 minutes',
 CASE WHEN u<>103 THEN $2::timestamptz-interval '5 minutes' END FROM generate_series(103,105) u`, poll.Value.String(), now)
	chats := pg.NewChatRepository(pool)
	for _, enabled := range []bool{false, true, true, false, false} {
		if err := chats.SetNotifyEnabled(ctx, common.ScopeUser, 101, string(common.NotifyPollReminders), enabled); err != nil {
			t.Fatal(err)
		}
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, -883, "streams", true); err != nil {
		t.Fatal(err)
	}
	sampler.Sample(ctx)
	current, ok := sampler.Activity()
	if !ok || current.Reminders != 2 || current.Answered != 1 || !current.At.Equal(now) {
		t.Fatal("missing or inaccurate reminder counts")
	}
	for i, want := range []scoring.ActivityWindow{
		{Days: 1, Players: 1, First: 1, Predictions: 1, Eligible: 3, Returned: 1, OptIns: 1, OptOuts: 1},
		{Days: 7, Players: 4, First: 2, Predictions: 5, Closed: 1, Settled: 1, Eligible: 2, Returned: 1, OptIns: 1, OptOuts: 1},
		{Days: 30, Players: 4, First: 3, Predictions: 6, Closed: 2, Settled: 2, Eligible: 1, Returned: 1, OptIns: 1, OptOuts: 1},
	} {
		if got := current.Windows[i]; got != want {
			t.Fatalf("window %d got %+v want %+v", i, got, want)
		}
	}
	if current.Windows[2].PerPlayer() != 1.5 {
		t.Fatal("predictions per player")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	sampler.Sample(cancelled)
	if latest, ok := sampler.Activity(); !ok || latest != current {
		t.Fatal("cancelled read overwrote cached activity")
	}
	run("UPDATE match_poll SET status='CANCELLED' WHERE id=$1", poll.Value)
	sampler.Sample(ctx)
	latest, ok := sampler.Activity()
	if !ok || latest.Windows[0].Players != 0 || latest.Windows[0].PerPlayer() != 0 || latest.Answered != 0 || latest.Reminders != 0 {
		t.Fatal("cancelled predictions still counted")
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if name := label.GetName(); name != "window" && name != "measure" {
					t.Fatal("unexpected activity dimension")
				}
			}
		}
	}
}
