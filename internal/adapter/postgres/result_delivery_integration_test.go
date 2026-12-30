//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"github.com/prometheus/client_golang/prometheus"
)

func TestResultDeliveryStatesAndReceiptRecovery(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	msg := int64(42)
	id := common.NewPollID()
	group := common.ChatID{Value: -883}
	poll := prediction.Poll{ID: id, ChatID: group, MatchID: m.ID, FirstTeamID: m.FirstTeam.ID, SecondTeamID: m.SecondTeam.ID,
		ClosesAt: m.ScheduledAt.Add(-3 * time.Hour), Status: prediction.PollClosed, TelegramMessageID: &msg}
	if _, err := pg.NewPredictionRepository(pool).SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	out := pg.NewOutbox(pool)
	if _, err := out.Enqueue(ctx, "MATCH_POLL", id.Value.String(), "telegram.match-result", `{"chatId":-883,"replyToMessageId":42}`); err != nil {
		t.Fatal(err)
	}
	run := func(query string) {
		t.Helper()
		if _, err := pool.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	sampler := pg.NewStateSampler(prometheus.NewRegistry(), pool)
	check := func(expected [6]int) {
		t.Helper()
		sampler.Sample(ctx)
		s, ok := sampler.DeliveryHealth()
		got := [6]int{s.Ready, s.Held, s.Deferred, s.Retry, s.Confirmed, s.Uncertain}
		if !ok || got != expected {
			t.Fatalf("states=%v want=%v available=%v", got, expected, ok)
		}
	}
	check([6]int{1})
	if err := out.HoldRecipient(ctx, group.Value, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check([6]int{0, 1})
	run("DELETE FROM outbox_recipient_hold; UPDATE outbox_event SET next_attempt_at=now()+interval '1 hour'")
	check([6]int{0, 0, 1})
	run("UPDATE outbox_event SET attempts=2")
	check([6]int{0, 0, 0, 1})
	run("UPDATE outbox_event SET attempts=20")
	check([6]int{0, 0, 0, 0, 0, 1})
	issues := func(want string) {
		t.Helper()
		rows, err := out.DeliveryIssues(ctx, group, 0, 7)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Reason != want || rows[0].First != "A" || rows[0].Second != "B" {
			t.Fatal("incorrect review")
		}
		if rows, err = out.DeliveryIssues(ctx, common.ChatID{Value: -882}, 0, 7); err != nil || len(rows) > 0 {
			t.Fatal("other group saw issues")
		}
	}
	issues("uncertain")
	none := func() {
		t.Helper()
		if n, err := out.AcknowledgeResults(ctx, 10); err != nil || n != 0 {
			t.Fatalf("unexpected recovery %d %v", n, err)
		}
	}
	none()
	run("UPDATE outbox_event SET published_at=now(),attempts=0")
	check([6]int{0, 0, 0, 0, 0, 1})
	run("UPDATE outbox_event SET published_at=NULL,discarded_at=now(); UPDATE tournament_event SET status='FINISHED'")
	check([6]int{})
	issues("archive")
	run("UPDATE tournament_event SET status='UPCOMING'; UPDATE esport_match SET status='FINISHED'")
	issues("review")
	run("UPDATE esport_match SET first_score=2,second_score=0; INSERT INTO telegram_delivery_receipt(delivery_key,response) SELECT id::text,'{}' FROM outbox_event")
	none()
	run("UPDATE outbox_event SET discarded_at=NULL,attempts=20")
	check([6]int{0, 0, 0, 0, 1})
	none()
	run("UPDATE telegram_delivery_receipt SET created_at=now()-interval '2 minutes'")
	none()
	run("UPDATE outbox_event SET occurred_at=now()-interval '3 minutes'; UPDATE match_poll SET status='CANCELLED'")
	none()
	run("UPDATE match_poll SET status='CLOSED',telegram_message_id=43")
	none()
	run("UPDATE match_poll SET telegram_message_id=42; UPDATE telegram_chat SET active=false")
	none()
	run("UPDATE telegram_chat SET active=true")
	rollback := errors.New("interrupt after unpin")
	if err := pg.RunInTx(ctx, pool, func(tx context.Context) error {
		n, err := out.AcknowledgeResults(tx, 1)
		if err != nil || n != 1 {
			t.Fatalf("missing ACK %d %v", n, err)
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal("unexpected transaction outcome")
	}
	check([6]int{0, 0, 0, 0, 1})
	job := pg.NewRecurringJob(pool, "confirm-results", 1)
	if err := job.Schedule(ctx); err != nil {
		t.Fatal(err)
	}
	_, count, err := job.Run(ctx, func(tx context.Context) (int, error) {
		n, err := out.AcknowledgeResults(tx, 1)
		if err != nil || n != 1 {
			return 0, errors.New("expected uncommitted confirmation")
		}
		_, err = pool.Exec(ctx, "UPDATE recurring_job SET lease_until=clock_timestamp()-interval '1 second'")
		return n, err
	})
	if count != 0 || !errors.Is(err, pg.ErrJobSuperseded) {
		t.Fatal("expired owner committed", err)
	}
	check([6]int{0, 0, 0, 0, 1})
	var workers sync.WaitGroup
	var total atomic.Int64
	for range 2 {
		workers.Go(func() {
			_, n, err := job.Run(ctx, func(tx context.Context) (int, error) { return out.AcknowledgeResults(tx, 1) })
			if err != nil {
				t.Error(err)
			}
			total.Add(int64(n))
		})
	}
	workers.Wait()
	none()
	check([6]int{})
	var finished, unpins, events int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE published_at IS NOT NULL AND event_type='telegram.match-result'),
 count(*) FILTER(WHERE event_type='telegram.poll-unpin'),count(*) FROM outbox_event`).Scan(&finished, &unpins, &events); err != nil || total.Load() != 1 || finished != 1 || unpins != 1 || events != 2 {
		t.Fatalf("ACKs=%d, finished=%d, unpins=%d, events=%d err=%v", total.Load(), finished, unpins, events, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	sampler.Sample(canceled)
	if _, ok := sampler.DeliveryHealth(); ok {
		t.Fatal("served failed sample")
	}
}
