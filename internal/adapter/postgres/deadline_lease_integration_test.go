//go:build integration

package postgres_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type movedDeadline struct {
	match competition.Match
	calls int
}

func (d *movedDeadline) MatchForDeadline(context.Context, competition.GameCode, string) (competition.Match, error) {
	d.calls++
	return d.match, nil
}

type expireBeforeAck struct {
	app.DeadlineResponses
	expire func()
}

func (d expireBeforeAck) AckDeadlineResponse(ctx context.Context, c competition.MatchDeadlineCheck) error {
	d.expire()
	return d.DeadlineResponses.AckDeadlineResponse(ctx, c)
}

func TestDeadlineTransferRollsBackOnLeaseLoss(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	clock := common.FixedClock(now)
	deadline := now.Add(18 * time.Second)
	m.ScheduledAt = &deadline
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	id := "lease-test"
	if _, err := polls.SavePoll(ctx, prediction.Poll{
		ID: common.NewPollID(), MatchID: m.ID, ChatID: common.ChatID{Value: -883}, Status: prediction.PollOpen,
		TelegramMessageID: new(int64(1)), TelegramPollID: &id, ClosesAt: deadline, BotManagedDeadline: true,
		Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2}}},
	}); err != nil {
		t.Fatal(err)
	}
	later := deadline.Add(time.Hour)
	m.ScheduledAt = &later
	provider := &movedDeadline{match: m}
	expired := false
	syncer := app.CompetitionSynchronization{
		Catalog: catalog, DeadlineChecks: catalog, DeadlineProvider: provider, Lock: pg.NewClusterLock(pool),
		Predictions: prediction.NewService(polls, earlyVoteGateway{}, clock), Clock: clock, Log: slog.Default(), Metrics: app.NewMetrics(prometheus.NewRegistry()),
		RunTx: func(ctx context.Context, fn func(context.Context) error) error { return pg.RunInTx(ctx, pool, fn) },
		DeadlineResponses: expireBeforeAck{catalog, func() {
			expired = true
			if _, err := pool.Exec(ctx, "UPDATE deadline_response SET available_at=now()"); err != nil {
				t.Fatal(err)
			}
		}},
	}
	check := func(want time.Time, pending int) {
		t.Helper()
		var scheduled, closes time.Time
		var count int
		err := pool.QueryRow(ctx, `SELECT m.scheduled_at,p.closes_at,(SELECT count(*) FROM deadline_response)
 FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.telegram_poll_id=$1`, id).Scan(&scheduled, &closes, &count)
		if err != nil || !scheduled.Equal(want) || !closes.Equal(want) || count != pending || provider.calls != 1 {
			t.Fatal("inconsistent schedule or extra provider call", count, provider.calls, err)
		}
	}
	syncer.CheckPollDeadlines(ctx)
	check(deadline, 1)
	syncer.ApplyDeadlineResponses(ctx)
	if !expired {
		t.Fatal("acknowledgement never reached")
	}
	check(deadline, 1)
	syncer.DeadlineResponses = catalog
	syncer.ApplyDeadlineResponses(ctx)
	check(later, 0)
}
