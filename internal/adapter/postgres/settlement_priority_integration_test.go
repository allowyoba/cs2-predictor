//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestOldClosedSettlementsProgressUnderContinuousDeadlines(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	clock := &oddsTestClock{now: time.Now().UTC().Truncate(time.Second)}
	savePoll := func(match competition.Match, index int, open bool) common.PollID {
		msg := int64(100 + index)
		key := fmt.Sprintf("priority-%d", index)
		p := prediction.Poll{ID: common.NewPollID(), ChatID: common.ChatID{Value: -883}, MatchID: match.ID, FirstTeamID: match.FirstTeam.ID, SecondTeamID: match.SecondTeam.ID, ClosesAt: *match.ScheduledAt,
			Status: prediction.PollClosed, TelegramMessageID: &msg, TelegramPollID: &key, BotManagedDeadline: true,
			Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2, Second: 0}}}}
		if open {
			p.Status = prediction.PollOpen
		}
		if _, err := polls.SavePoll(ctx, p); err != nil {
			t.Fatal(err)
		}
		if !open {
			if err := polls.SaveVote(ctx, prediction.Vote{PollID: p.ID, UserID: common.UserID{Value: 1}, DisplayName: "A", OptionIndex: 0, VotedAt: p.ClosesAt.Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}
		return p.ID
	}
	deadline := clock.now.Add(15 * time.Second)
	m.ScheduledAt = &deadline
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	urgent := savePoll(m, 0, true)
	const total = 12
	for i := 1; i <= total+1; i++ {
		match := m
		match.ID = common.NewMatchID()
		match.ExternalID = fmt.Sprintf("priority-%d", i)
		start := clock.now.Add(-time.Duration(i) * time.Hour)
		match.ScheduledAt = &start
		match.Status = competition.MatchFinished
		match.Score = &competition.MatchScore{First: 2}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		savePoll(match, i, false)
		if err := catalog.QueueMatchSettlement(ctx, match.ID, false); err != nil {
			t.Fatal(err)
		}
		if i <= total {
			if _, err := pool.Exec(ctx, `UPDATE pending_match_settlement SET enqueued_at=now()-interval '2 minutes' WHERE match_id=$1`, match.ID.Value); err != nil {
				t.Fatal(err)
			}
		}
	}
	tx := func(ctx context.Context, fn func(context.Context) error) error { return pg.RunInTx(ctx, pool, fn) }
	scores, outbox := pg.NewScoringRepository(pool), pg.NewOutbox(pool)
	reg := prometheus.NewRegistry()
	s := app.CompetitionSynchronization{
		Catalog: catalog, DeadlineChecks: catalog, Clock: clock, Predictions: prediction.NewService(polls, earlyVoteGateway{}, clock),
		Settlement:      app.NewResultSettlementService(polls, scores, pg.NewSettlementRepository(pool), scoring.NewService(polls, scores, clock), outbox, clock, tx),
		EventCompletion: app.NewEventCompletionService(catalog, pg.NewSubscriptionRepository(pool), pg.NewChatRepository(pool), scores, nil, outbox, clock, tx, nil),
		Lock:            pg.NewClusterLock(pool), Log: slog.Default(), Metrics: app.NewMetrics(reg),
	}
	verify := func(want int) {
		t.Helper()
		var settled, queued, results, awards int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM match_settlement),(SELECT count(*) FROM pending_match_settlement),
    (SELECT count(*) FROM outbox_event WHERE event_type='telegram.match-result'),(SELECT count(*) FROM score_award)`).Scan(&settled, &queued, &results, &awards); err != nil {
			t.Fatal(err)
		}
		if settled != want || queued != total+1-want || results != want || awards != want {
			t.Fatalf("want=%d settled=%d queued=%d results=%d awards=%d", want, settled, queued, results, awards)
		}
	}
	start := time.Now()
	for i := 1; i <= total; i++ {
		s.RetryPendingSettlements(ctx)
		verify(i)
	}
	t.Logf("closed=%d calls=%d elapsed_ms=%d", total, total, time.Since(start).Milliseconds())
	s.RetryPendingSettlements(ctx)
	verify(total)
	if testutil.ToFloat64(s.Metrics.BusinessCalls.WithLabelValues("settlement_retry", "aged")) != total {
		t.Fatal("old task accounting")
	}
	clock.now = deadline
	s.CloseDuePolls(ctx)
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM match_poll WHERE id=$1`, urgent.Value).Scan(&status); err != nil || status != "CLOSED" {
		t.Fatal("deadline missed")
	}
	s.RetryPendingSettlements(ctx)
	s.RetryPendingSettlements(ctx)
	verify(total + 1)
}

type unavailableClosure struct{ earlyVoteGateway }

func (unavailableClosure) Close(context.Context, prediction.Poll) error {
	return context.DeadlineExceeded
}

func TestSettlementRetriesAfterFailedClosure(t *testing.T) {
	t.Run("compact", func(t *testing.T) { testSettlementClosure(t, false) })
	t.Run("split", func(t *testing.T) { testSettlementClosure(t, true) })
}

func testSettlementClosure(t *testing.T, split bool) {
	pool, ctx, m := normalizationFixture(t)
	catalog, polls := pg.NewCompetitionRepository(pool), pg.NewPredictionRepository(pool)
	scores, outbox := pg.NewScoringRepository(pool), pg.NewOutbox(pool)
	clock := common.SystemUTCClock()
	msg, key := int64(100), "closure"
	p := prediction.Poll{ID: common.NewPollID(), ChatID: common.ChatID{Value: -883}, MatchID: m.ID, FirstTeamID: m.FirstTeam.ID, SecondTeamID: m.SecondTeam.ID, ClosesAt: *m.ScheduledAt,
		Status: prediction.PollOpen, TelegramMessageID: &msg, TelegramPollID: &key,
		Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2}}}}
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	m.Status, m.Score = competition.MatchFinished, &competition.MatchScore{First: 2}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := catalog.QueueMatchSettlement(ctx, m.ID, true); err != nil {
		t.Fatal(err)
	}
	tx := func(ctx context.Context, fn func(context.Context) error) error { return pg.RunInTx(ctx, pool, fn) }
	s := app.CompetitionSynchronization{
		Catalog: catalog, Clock: clock, Predictions: prediction.NewService(polls, unavailableClosure{}, clock),
		Settlement:      app.NewResultSettlementService(polls, scores, pg.NewSettlementRepository(pool), scoring.NewService(polls, scores, clock), outbox, clock, tx),
		EventCompletion: app.NewEventCompletionService(catalog, pg.NewSubscriptionRepository(pool), pg.NewChatRepository(pool), scores, nil, outbox, clock, tx, nil),
		Lock:            pg.NewClusterLock(pool), Log: slog.Default(),
	}
	verify := func(want int) {
		t.Helper()
		var pending, settled, results, awards int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM pending_match_settlement),(SELECT count(*) FROM match_settlement),(SELECT count(*) FROM outbox_event WHERE event_type='telegram.match-result'),(SELECT count(*) FROM score_award)`).Scan(&pending, &settled, &results, &awards); err != nil {
			t.Fatal(err)
		}
		ready, err := scores.EventSettlementsReady(ctx, p.ChatID, m.EventID)
		if err != nil || ready != (want == 1) || pending != 1-want || settled != want || results != want || awards != want {
			t.Fatalf("ready=%v pending=%d settled=%d results=%d awards=%d err=%v", ready, pending, settled, results, awards, err)
		}
	}
	if split {
		s.PollClosures = catalog
		s.Predictions = prediction.NewService(polls, nil, clock)
	}
	s.RetryPendingSettlements(ctx)
	verify(0)
	if err := polls.SaveVote(ctx, prediction.Vote{PollID: p.ID, UserID: common.UserID{Value: 1}, DisplayName: "A", OptionIndex: 0, VotedAt: p.ClosesAt.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if split {
		delivery := prediction.NewService(polls, earlyVoteGateway{}, clock)
		if n, err := catalog.DeliverPollClosures(ctx, p.ClosesAt.Add(-time.Hour), delivery.DeliverClosure); err != nil || n != 1 {
			t.Fatalf("delivered=%d error=%v", n, err)
		}
	} else {
		if _, err := pool.Exec(ctx, `UPDATE pending_match_settlement SET retry_at=now()`); err != nil {
			t.Fatal(err)
		}
		s.Predictions = prediction.NewService(polls, earlyVoteGateway{}, clock)
	}
	s.RetryPendingSettlements(ctx)
	s.RetryPendingSettlements(ctx)
	verify(1)
}
