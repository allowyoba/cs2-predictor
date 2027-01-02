//go:build integration

package postgres_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestScheduledLockIdleMinute(t *testing.T) {
	_, ctx := newTestPool(t)
	cfg, err := pgxpool.ParseConfig(sharedDSN)
	if err != nil {
		t.Fatal(err)
	}
	trace := new(voteTrace)
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	clock := common.SystemUTCClock()
	if ok, err := polls.BufferEarlyVote(ctx, "unlinked", prediction.TelegramVote{UserID: common.UserID{Value: 1}, UpdateID: 1, ReceivedAt: clock.Now()}); !ok || err != nil {
		t.Fatal(err)
	}
	run := func(name string, forecasts common.ClusterLock) (int64, int64) {
		t.Helper()
		lock := pg.NewScheduledLock(pool)
		syncer := app.CompetitionSynchronization{Lock: lock, Clock: clock, Log: slog.Default(), Metrics: app.NewMetrics(prometheus.NewRegistry()), Reactions: catalog, Snapshots: catalog, Predictions: prediction.NewService(polls, earlyVoteGateway{}, clock)}
		delivery := app.OutboxDispatcher{Lock: lock, Outbox: pg.NewOutbox(pool), BatchSize: 20, Log: slog.Default()}
		ai := app.AIPredictor{Lock: forecasts, Store: pg.NewAIPredictionRepository(pool), Clock: clock, Log: slog.Default()}
		reminders := app.PollReminderScheduler{Lock: forecasts, Predictions: polls, Clock: clock, Lead: time.Minute, Log: slog.Default()}
		market := app.OddsLifecycle{Lock: forecasts, Store: pg.NewMarketPreviews(pool, "book"), Provider: &oddsTestProvider{}, Catalog: catalog, Clock: clock, Log: slog.Default()}
		tick := func(second int) {
			if second == 0 {
				ai.Dispatch(ctx)
				reminders.Dispatch(ctx)
				market.RefreshPreviews(ctx)
			}
			if second%2 == 0 {
				syncer.ApplyPendingMatches(ctx)
				delivery.Dispatch(ctx)
			}
			if second%5 == 0 {
				syncer.ProcessEventReactions(ctx)
				syncer.RecoverPollVotes(ctx)
				syncer.CloseDuePolls(ctx)
			}
		}
		tick(0)
		before := pool.Stat().AcquireCount()
		trace.queries.Store(0)
		start := time.Now()
		for second := range 60 {
			tick(second)
		}
		queries, acquires := trace.queries.Load(), pool.Stat().AcquireCount()-before
		t.Logf("%s ticks=99 queries=%d acquires=%d elapsed=%s", name, queries, acquires, time.Since(start))
		return queries, acquires
	}
	fullQ, fullA := run("baseline", pg.NewClusterLock(pool))
	idleQ, idleA := run("scheduled", pg.NewScheduledLock(pool))
	if idleQ != 99 || idleA != 99 || fullQ <= idleQ || fullA <= idleA {
		t.Fatal("empty queues should use one query and one session per tick")
	}
}

func TestScheduledLockRechecksWorkAndPreservesOwnership(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	lock, peer := pg.NewScheduledLock(pool), pg.NewClusterLock(pool)
	check := func(name string, want bool) {
		t.Helper()
		name = "cs2predictor:" + name
		ran := false
		held, err := lock.Execute(ctx, name, func(ctx context.Context) error {
			ran = true
			competing, err := peer.Execute(ctx, name, func(context.Context) error { t.Fatal("competing owner"); return nil })
			if competing || err != nil {
				t.Fatalf("competing lock=%t err=%v", competing, err)
			}
			return nil
		})
		if held != want || ran != want || err != nil {
			t.Fatalf("%s held=%t ran=%t err=%v", name, held, ran, err)
		}
	}
	exec := func(query string) {
		t.Helper()
		if _, err := pool.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"event-reactions", "apply-match-snapshots", "outbox", "recover-poll-votes", "close-due-polls", "ai-predictor", "market-previews", "poll-reminders"} {
		check(name, false)
	}
	check("synchronize-matches", true)
	exec("INSERT INTO match_snapshot(payload) VALUES('batch')")
	check("apply-match-snapshots", true)
	exec("UPDATE match_snapshot SET attempts=1,retry_at=now()+interval '1 minute'")
	check("apply-match-snapshots", false)
	exec("UPDATE match_snapshot SET retry_at=now()")
	check("apply-match-snapshots", true)
	if err := pg.NewCompetitionRepository(pool).QueueEventReaction(ctx, m.EventID, false); err != nil {
		t.Fatal(err)
	}
	check("event-reactions", true)
	exec("UPDATE event_reaction SET dead=true")
	check("event-reactions", false)
	exec("INSERT INTO outbox_recipient_hold VALUES('1',now())")
	check("outbox", true)
	out := pg.NewOutbox(pool)
	if _, err := out.Pending(ctx, 1); err != nil {
		t.Fatal(err)
	}
	check("outbox", false)
	if _, err := out.Enqueue(ctx, "fixture", "1", "telegram.match-result", "{}"); err != nil {
		t.Fatal(err)
	}
	check("outbox", true)
	polls := pg.NewPredictionRepository(pool)
	p := prediction.Poll{ID: common.NewPollID(), MatchID: m.ID, ChatID: common.ChatID{Value: -883}, Status: prediction.PollOpen, ClosesAt: time.Now().Add(time.Hour)}
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	check("close-due-polls", false)
	exec("UPDATE match_poll SET telegram_poll_id='live', telegram_message_id=42")
	check("poll-reminders", true)
	exec("UPDATE match_poll SET reminded_at=now()")
	check("poll-reminders", false)
	check("ai-predictor", false)
	exec("INSERT INTO notification_preference(scope,subject_id,kind,enabled) SELECT 'chat',chat_id,'ai_participant',true FROM match_poll")
	check("ai-predictor", true)
	exec("UPDATE match_poll SET closes_at=now()-interval '1 second'")
	check("close-due-polls", true)
	exec("UPDATE match_poll SET status='CLOSED'")
	check("close-due-polls", false)
	check("ai-predictor", false)
	exec("INSERT INTO ai_prediction_attempt(match_id,attempted_at,status) SELECT match_id,now(),'REQUESTED' FROM match_poll")
	check("ai-predictor", true)
	exec("INSERT INTO pending_poll_closure(poll_id) SELECT id FROM match_poll")
	check("close-due-polls", true)
	exec("DELETE FROM pending_poll_closure")
	if ok, err := polls.BufferEarlyVote(ctx, "early", prediction.TelegramVote{UserID: common.UserID{Value: 1}, UpdateID: 1, ReceivedAt: time.Now()}); !ok || err != nil {
		t.Fatal(err)
	}
	check("close-due-polls", false)
	check("recover-poll-votes", false)
	exec("UPDATE match_poll SET telegram_poll_id='early'")
	check("close-due-polls", false)
	check("recover-poll-votes", true)
	exec("UPDATE match_poll SET status='CANCELLED'")
	check("recover-poll-votes", false)
}
