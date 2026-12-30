//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type closureGateway struct {
	earlyVoteGateway
	closed, cancelled int
}

func (g *closureGateway) Close(context.Context, prediction.Poll) error  { g.closed++; return nil }
func (g *closureGateway) Cancel(context.Context, prediction.Poll) error { g.cancelled++; return nil }

func TestDeliveryPollClosure(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog, polls := pg.NewCompetitionRepository(pool), pg.NewPredictionRepository(pool)
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(time.Hour)
	m.ScheduledAt = &deadline
	msg, key := int64(100), "split-close"
	p := prediction.Poll{ID: common.NewPollID(), ChatID: common.ChatID{Value: -883}, MatchID: m.ID, ClosesAt: deadline, Status: prediction.PollOpen, TelegramMessageID: &msg, TelegramPollID: &key}
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	gateway := &closureGateway{}
	service := prediction.NewService(polls, gateway, common.SystemUTCClock())
	queue := func(status competition.MatchStatus) {
		t.Helper()
		m.Status = status
		if err := pg.RunInTx(ctx, pool, func(ctx context.Context) error {
			if _, err := catalog.SaveMatch(ctx, m); err != nil {
				return err
			}
			return catalog.QueuePollClosures(ctx, m)
		}); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(status prediction.PollStatus, pending int) {
		t.Helper()
		current, err := polls.FindPoll(ctx, p.ID)
		if err != nil || current == nil || current.Status != status {
			t.Fatalf("expected %s, err=%v", status, err)
		}
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM pending_poll_closure").Scan(&n); err != nil || n != pending {
			t.Fatalf("pending=%d err=%v", n, err)
		}
	}
	deliver := func(at time.Time, want int) {
		t.Helper()
		if n, err := catalog.DeliverPollClosures(ctx, at, service.DeliverClosure); err != nil || n != want {
			t.Fatalf("closed=%d err=%v", n, err)
		}
	}
	queue(competition.MatchRunning)
	queue(competition.MatchRunning)
	verify(prediction.PollOpen, 1)
	queue(competition.MatchNotStarted)
	deliver(now, 0)
	verify(prediction.PollOpen, 0)
	queue(competition.MatchRunning)
	// Simulate process loss after stopPoll and before the database commit.
	_, err := catalog.DeliverPollClosures(ctx, now, func(ctx context.Context, id common.PollID, status prediction.PollStatus) error {
		if err := service.DeliverClosure(ctx, id, status); err != nil {
			return err
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	verify(prediction.PollOpen, 1)
	deliver(now, 0)
	if _, err := pool.Exec(ctx, "UPDATE pending_poll_closure SET retry_at=now()"); err != nil {
		t.Fatal(err)
	}
	catalog = pg.NewCompetitionRepository(pool)
	deliver(now, 1)
	deliver(deadline, 0)
	verify(prediction.PollClosed, 0)
	queue(competition.MatchForfeit)
	deliver(now, 1)
	queue(competition.MatchCancelled)
	deliver(now, 0)
	verify(prediction.PollCancelled, 0)
	if gateway.closed != 2 || gateway.cancelled != 1 {
		t.Fatal("unexpected Telegram calls")
	}
}
