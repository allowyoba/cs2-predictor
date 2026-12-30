//go:build integration

package postgres_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type voteTrace struct{ queries atomic.Int64 }

func (v *voteTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	v.queries.Add(1)
	return ctx
}
func (*voteTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Run with -benchtime=1x. Each sample includes votes, changes and redelivery.
func BenchmarkVoteInbox(b *testing.B) {
	b.Run("serial", func(b *testing.B) { voteLoad(b, 1) })
	b.Run("burst", func(b *testing.B) { voteLoad(b, 16) })
}
func TestConcurrentVoteInbox(t *testing.T) {
	voteLoad(t, 16)
}
func voteLoad(b testing.TB, workers int) {
	bench, measured := b.(*testing.B)
	iterations := 1
	if measured {
		iterations = bench.N
	}
	_, ctx := newTestPool(b)
	cfg, err := pgxpool.ParseConfig(sharedDSN)
	if err != nil {
		b.Fatal(err)
	}
	cfg.MaxConns = 8
	trace := new(voteTrace)
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer pool.Close()
	const telegramPoll = "unbound-poll"
	svc, poll := seedVoteLoad(b, ctx, pool, telegramPoll)
	polls := pg.NewPredictionRepository(pool)
	const users = 96
	samples := make([]time.Duration, 0, iterations*users*3)
	if measured {
		bench.ResetTimer()
	}
	initial := pool.Stat()
	trace.queries.Store(0)
	for n := 0; n < iterations; n++ {
		for pass := 0; pass < 3; pass++ {
			times := make([]time.Duration, users)
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := w; i < users; i += workers {
						phase := min(pass, 1)
						vote := prediction.TelegramVote{UserID: common.UserID{Value: int64(1 + i)}, UpdateID: int64(1 + i + users*(n*2+phase)), OptionIDs: []int{phase}, ReceivedAt: time.Now(), DisplayName: "Player"}
						start := time.Now()
						if err := svc.ReceiveTelegramVote(ctx, 1, telegramPoll, vote); err != nil {
							b.Error(err)
						}
						times[i] = time.Since(start)
					}
				}()
			}
			wg.Wait()
			samples = append(samples, times...)
		}
	}
	if measured {
		bench.StopTimer()
		total := float64(len(samples))
		bench.ReportMetric(float64(trace.queries.Load())/total, "queries/update")
		bench.ReportMetric(float64(pool.Stat().EmptyAcquireWaitTime()-initial.EmptyAcquireWaitTime())/total/1e6, "pool-ms/update")
		slices.Sort(samples)
		for name, pct := range map[string]int{"p50-ms": 50, "p95-ms": 95, "p99-ms": 99} {
			bench.ReportMetric(float64(samples[(len(samples)*pct-1)/100])/1e6, name)
		}
	}
	var queued, receipts int
	if err := pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM early_telegram_vote), (SELECT count(*) FROM telegram_vote_receipt)").Scan(&queued, &receipts); err != nil || queued != 0 || receipts != users*2*iterations {
		b.Fatal("queue or receipt mismatch", queued, receipts, err)
	}
	votes, err := polls.Votes(ctx, poll.ID)
	if err != nil || len(votes) != users {
		b.Fatal("missing votes", err)
	}
	for _, v := range votes {
		if v.OptionIndex != 1 {
			b.Fatal("stale vote")
		}
	}
}

func seedVoteLoad(b testing.TB, ctx context.Context, pool *pgxpool.Pool, telegramPoll string) (*prediction.Service, prediction.Poll) {
	b.Helper()
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	chats := pg.NewChatRepository(pool)
	clock := &oddsTestClock{now: time.Now().UTC().Truncate(time.Microsecond)}
	chatID := common.ChatID{Value: -1324}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleEN, Active: true, Timezone: "UTC"}); err != nil {
		b.Fatal(err)
	}
	event, err := catalog.SaveEvent(ctx, competition.Event{
		ID: common.NewEventID(), ExternalID: telegramPoll, Provider: "PANDASCORE", Game: competition.GameCS2,
		Name: "Early Votes", Status: competition.EventUpcoming,
	})
	if err != nil {
		b.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	start := clock.now.Add(time.Hour)
	match, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: telegramPoll,
		Format: format, Status: competition.MatchNotStarted, ScheduledAt: &start,
		FirstTeam:  &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "early-a"},
		SecondTeam: &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "early-b"},
	})
	if err != nil {
		b.Fatal(err)
	}

	gateway := earlyVoteGateway{send: func() (prediction.SentPoll, error) {
		return prediction.SentPoll{PollID: telegramPoll, MessageID: 1}, nil
	}}
	svc := prediction.NewService(polls, gateway, clock)
	poll, _, err := svc.Ensure(ctx, match, chatID, nil)
	if err != nil {
		b.Fatal(err)
	}

	return svc, poll
}

func TestOppositeVoteBatches(t *testing.T) {
	pool, ctx := newTestPool(t)
	polls := pg.NewPredictionRepository(pool)
	const players = 48
	names := []string{"match-a", "match-b"}
	start := time.Now().UTC().Truncate(time.Microsecond)
	var jobs []func()
	var wg sync.WaitGroup
	for j, name := range names {
		svc, _ := seedVoteLoad(t, ctx, pool, name)
		for pass := 0; pass < 2; pass++ {
			for i := 0; i < players; i++ {
				user := 1 + i
				if j == 1 {
					user = players - i
				}
				seq := 1 + players*(2*j+pass) + i
				vote := prediction.TelegramVote{UserID: common.UserID{Value: int64(user)}, UpdateID: int64(seq), OptionIDs: []int{pass}, ReceivedAt: start.Add(time.Duration(seq) * time.Microsecond), DisplayName: "Player"}
				if ok, err := polls.EnqueueTelegramVote(ctx, 1, name, vote); err != nil || !ok {
					t.Fatal("enqueue", err)
				}
			}
		}
		jobs = append(jobs, func() {
			err := svc.ReceiveTelegramVote(ctx, 1, name, prediction.TelegramVote{UserID: common.UserID{Value: 1}, UpdateID: int64(1000 + j), OptionIDs: []int{2}, ReceivedAt: time.Now(), DisplayName: "Player"})
			if err != nil {
				t.Error(err)
			}
		})
	}
	for _, job := range jobs {
		wg.Go(job)
	}
	wg.Wait()
	var pending, final, revisions int
	err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM early_telegram_vote),
 (SELECT count(*) FROM prediction_vote WHERE option_index=CASE WHEN user_id=1 THEN 2 ELSE 1 END),
 (SELECT count(*) FROM prediction_vote_revision)`).Scan(&pending, &final, &revisions)
	if err != nil || pending != 0 || final != 2*players || revisions != 4*players+2 {
		time.Sleep(time.Second)
		var n int
		if statErr := pool.QueryRow(ctx, "SELECT deadlocks FROM pg_stat_database WHERE datname=current_database()").Scan(&n); statErr != nil {
			t.Fatal(statErr)
		}
		t.Fatal("pending, correct choices, revisions, database deadlocks", pending, final, revisions, n, err)
	}
}
