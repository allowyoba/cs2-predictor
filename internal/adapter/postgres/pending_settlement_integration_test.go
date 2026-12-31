//go:build integration

package postgres_test

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestRecoverMissingSettlementsPreservesClaimAndPublishesOnce(t *testing.T) {
	t.Run("age", func(t *testing.T) { checkRecoveryLatency(t, false) })
	t.Run("row cap", func(t *testing.T) { checkRecoveryLatency(t, true) })
}

func checkRecoveryLatency(t *testing.T, bySize bool) {
	t.Helper()
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	clock := common.SystemUTCClock()
	id := common.NewPollID()
	messageID := int64(42)
	poll := prediction.Poll{ID: id, ChatID: common.ChatID{Value: -883}, MatchID: m.ID,
		FirstTeamID: m.FirstTeam.ID, SecondTeamID: m.SecondTeam.ID, ClosesAt: *m.ScheduledAt,
		Status: prediction.PollClosed, TelegramMessageID: &messageID,
		Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2, Second: 0}}}}
	if _, err := polls.SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	if err := polls.SaveVote(ctx, prediction.Vote{PollID: id, UserID: common.UserID{Value: 1}, DisplayName: "A", OptionIndex: 0, VotedAt: m.ScheduledAt.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	recoverCount := func(want int) {
		t.Helper()
		if got, err := catalog.RecoverMissingSettlements(ctx, 1); err != nil || got != want {
			t.Fatalf("restored %d, want %d, err=%v", got, want, err)
		}
	}
	recoverCount(0)
	m.Status = competition.MatchFinished
	m.Score = &competition.MatchScore{First: 2, Second: 0}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE match_poll SET status='CANCELLED'")
	recoverCount(0)
	exec("UPDATE match_poll SET status='CLOSED',telegram_message_id=NULL")
	recoverCount(0)
	exec("UPDATE match_poll SET telegram_message_id=42;UPDATE esport_match SET first_score=NULL,second_score=NULL")
	recoverCount(0)
	exec("UPDATE esport_match SET first_score=2,second_score=0")
	var workers sync.WaitGroup
	var restored atomic.Int64
	for range 2 {
		workers.Go(func() {
			count, err := catalog.RecoverMissingSettlements(ctx, 1)
			if err != nil {
				t.Error(err)
			}
			restored.Add(int64(count))
		})
	}
	workers.Wait()
	if restored.Load() != 1 {
		t.Fatal("concurrent recovery did not restore exactly one job")
	}
	items, err := catalog.ClaimPendingSettlements(ctx, 1)
	if err != nil || len(items) != 1 {
		t.Fatal("expected a single claim")
	}
	recoverCount(0)
	if again, err := catalog.ClaimPendingSettlements(ctx, 1); err != nil || len(again) != 0 {
		t.Fatal("recovery reset an active lease")
	}
	if err := catalog.ClearPendingSettlement(ctx, items[0]); err != nil {
		t.Fatal(err)
	}
	recoverCount(1)
	tx := func(ctx context.Context, fn func(context.Context) error) error { return pg.RunInTx(ctx, pool, fn) }
	scores := pg.NewScoringRepository(pool)
	outbox := pg.NewOutbox(pool)
	subs := pg.NewSubscriptionRepository(pool)
	chats := pg.NewChatRepository(pool)
	reg := prometheus.NewRegistry()
	syncer := app.CompetitionSynchronization{
		Catalog: catalog, Predictions: prediction.NewService(polls, nil, clock), Clock: clock,
		Settlement:      app.NewResultSettlementService(polls, scores, pg.NewSettlementRepository(pool), scoring.NewService(polls, scores, clock), outbox, clock, tx),
		EventCompletion: app.NewEventCompletionService(catalog, subs, chats, scores, nil, outbox, clock, tx, nil),
		Lock:            pg.NewClusterLock(pool), Log: slog.Default(), Metrics: app.NewMetrics(reg),
	}
	syncer.RetryPendingSettlements(ctx)
	recoverCount(0)
	syncer.RecoverMissingSettlements(ctx)
	syncer.RetryPendingSettlements(ctx)
	var awards, results, pending int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM score_award),
   (SELECT count(*) FROM outbox_event WHERE event_type='telegram.match-result'),
   (SELECT count(*) FROM pending_match_settlement)`).Scan(&awards, &results, &pending); err != nil || awards != 1 || results != 1 || pending != 0 {
		t.Fatalf("awards=%d results=%d pending=%d err=%v", awards, results, pending, err)
	}
	sampler := pg.NewStateSampler(reg, pool)
	checkWindows := func(wantSeconds float64, counts [3]float64) {
		t.Helper()
		sampler.Sample(ctx)
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]float64{}
		for _, family := range families {
			if family.GetName() != "bot_database_state" {
				continue
			}
			for _, metric := range family.Metric {
				values[metric.Label[0].GetValue()] = metric.GetGauge().GetValue()
			}
		}
		for i, window := range []string{"24h", "7d", "30d"} {
			n, ok := values["result_delivery_samples_"+window]
			p95, has := values["result_delivery_p95_seconds_"+window]
			if !ok || !has || n != counts[i] || p95 != counts[i]*wantSeconds {
				t.Fatalf("%s delivery samples=%v p95=%v", window, n, p95)
			}
		}
	}
	checkLatency := func(n, seconds float64) { t.Helper(); checkWindows(seconds, [3]float64{n, n, n}) }
	checkLatency(0, 0)
	exec(`UPDATE esport_match SET result_observed_at=now()-interval '3 minutes';
       INSERT INTO telegram_delivery_receipt(delivery_key,response,created_at)
       SELECT id::text,'{}',now()-interval '1 minute' FROM outbox_event WHERE event_type='telegram.match-result';
       UPDATE outbox_event SET occurred_at=now()-interval '2 minutes' WHERE event_type='telegram.match-result'`)
	checkLatency(1, 120)
	exec("UPDATE outbox_event SET discarded_at=now() WHERE event_type='telegram.match-result'")
	checkLatency(0, 0)
	exec("UPDATE outbox_event SET discarded_at=NULL WHERE event_type='telegram.match-result'; UPDATE match_poll SET telegram_message_id=43")
	checkLatency(0, 0)
	exec("UPDATE match_poll SET telegram_message_id=42")
	checkLatency(1, 120)
	exec("UPDATE telegram_delivery_receipt SET created_at=now()+interval '1 hour'")
	checkLatency(0, 0)
	exec(`UPDATE telegram_delivery_receipt SET created_at=now()-interval '1 minute';
		UPDATE outbox_event SET payload=jsonb_set(payload,'{chatId}','0') WHERE event_type='telegram.match-result'`)
	checkLatency(0, 0)
	exec(`UPDATE outbox_event SET payload=jsonb_set(payload,'{chatId}',to_jsonb(p.chat_id)) FROM match_poll p
		WHERE event_type='telegram.match-result' AND aggregate_id=p.id::text;
		UPDATE telegram_delivery_receipt SET created_at=m.result_observed_at+interval '2 minutes' FROM esport_match m`)
	checkLatency(1, 120)
	exec(`UPDATE outbox_event SET published_at=now() WHERE event_type='telegram.match-result';
 WITH copies AS (
 INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,published_at,discarded_at)
 SELECT gen_random_uuid(),aggregate_type,aggregate_id,event_type,
 CASE WHEN bad THEN jsonb_set(payload,'{chatId}','0') ELSE payload END,occurred_at,
 CASE WHEN bad THEN now() END,CASE WHEN NOT bad THEN now() END
 FROM outbox_event CROSS JOIN (VALUES(true),(false)) t(bad) WHERE event_type='telegram.match-result'
 RETURNING id,occurred_at)
 INSERT INTO telegram_delivery_receipt(delivery_key,response,created_at)
 SELECT id::text,'{}',occurred_at FROM copies`)
	retention := pg.NewRetentionRepository(pool)
	if bySize {
		exec(`INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,published_at)
 VALUES(gen_random_uuid(),'TEST','latest','test','{}',now(),now()+interval '1 minute')`)
		if n, err := retention.DeletePublishedOutboxExceeding(ctx, 1); err != nil || n != 3 {
			t.Fatalf("cap: %d %v", n, err)
		}
	} else if n, err := retention.DeletePublishedOutboxBefore(ctx, time.Now().Add(time.Hour)); err != nil || n != 3 {
		t.Fatalf("retention: %d %v", n, err)
	}
	var kept int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM telegram_delivery_receipt WHERE result_poll_id IS NOT NULL").Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("linked receipts: %d %v", kept, err)
	}
	checkLatency(1, 120)
	exec("UPDATE match_settlement SET needs_vote_recount=true")
	checkLatency(0, 0)
	exec("UPDATE match_settlement SET needs_vote_recount=false")
	shift := func(interval string) {
		t.Helper()
		if _, err := pool.Exec(ctx, "UPDATE telegram_delivery_receipt SET created_at=created_at-$1::interval,result_queued_at=result_queued_at-$1::interval", interval); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "UPDATE esport_match SET result_observed_at=result_observed_at-$1::interval", interval); err != nil {
			t.Fatal(err)
		}
	}
	shift("2 days")
	checkWindows(120, [3]float64{0, 1, 1})
	shift("6 days")
	checkWindows(120, [3]float64{0, 0, 1})
	shift("23 days")
	checkLatency(0, 0)
	shift("-31 days")
	checkLatency(1, 120)
	exec("UPDATE match_settlement SET revision=2")
	checkLatency(0, 0)
	exec(`INSERT INTO early_telegram_vote(telegram_poll_id,update_id,user_id,option_index,display_name,received_at)
 VALUES ('pending',1,1,0,'',now()),('pending',2,1,NULL,'',now())`)
	recoverCount(0)
	exec("UPDATE match_poll SET telegram_poll_id='unrelated'")
	recoverCount(0)
	exec("UPDATE match_poll SET telegram_poll_id='pending'")
	recoverCount(1)
	recoverCount(0)
	exec("DELETE FROM early_telegram_vote; DELETE FROM pending_match_settlement")
	recoverCount(0)
	exec("UPDATE match_settlement SET needs_vote_recount=true")
	recoverCount(1)
	recoverCount(0)
}

func TestIdleSettlementRetrySkipsMatchLock(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	// A nil lock also catches any attempt to acquire it on an idle queue.
	syncer := app.CompetitionSynchronization{Catalog: catalog, Log: slog.Default()}
	idle := func() {
		t.Helper()
		before := pool.Stat().AcquireCount()
		syncer.RetryPendingSettlements(ctx)
		if n := pool.Stat().AcquireCount() - before; n != 1 {
			t.Fatalf("idle retry acquired %d connections", n)
		}
	}
	idle()
	if _, err := pool.Exec(ctx, `INSERT INTO pending_match_settlement(match_id,retry_at) VALUES($1,now()+interval '1 hour')`, m.ID.Value); err != nil {
		t.Fatal(err)
	}
	idle()
	if _, err := pool.Exec(ctx, `UPDATE pending_match_settlement SET retry_at=now()`); err != nil {
		t.Fatal(err)
	}
	if due, err := catalog.SettlementDue(ctx); err != nil || !due {
		t.Fatal("missed due retry", err)
	}
	items, err := catalog.ClaimPendingSettlements(ctx, 1)
	if err != nil || len(items) != 1 || items[0].MatchID != m.ID {
		t.Fatal("claim failed", err)
	}
	idle()
}
