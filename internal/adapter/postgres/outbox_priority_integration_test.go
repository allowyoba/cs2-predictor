//go:build integration

package postgres_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	pg "cybersport-predictor/internal/adapter/postgres"
)

func TestOutboxPriorityRespectsOrderAndAge(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)
	send := func(kind string, dest int, age int) uuid.UUID {
		t.Helper()
		id, err := outbox.Enqueue(ctx, "test", "item", "telegram."+kind, fmt.Sprintf(`{"chatId":%d}`, dest))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE outbox_event SET occurred_at=now()-make_interval(secs=>$2) WHERE id=$1`, id, age); err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldest := send("annual-digest", -1, 180)
	background := send("monthly-digest", -2, 50)
	earlier := send("monthly-digest", -3, 45)
	emit := send("match-result", -3, 20)
	reminder := send("poll-reminder", -4, 10)
	check := func(want ...uuid.UUID) {
		t.Helper()
		batch, err := outbox.Pending(ctx, len(want))
		if err != nil {
			t.Fatal(err)
		}
		if len(batch) != len(want) {
			t.Fatalf("got %d entries, want %d", len(batch), len(want))
		}
		for i, msg := range batch {
			if msg.ID != want[i] {
				t.Fatalf("wrong priority at %d of %d (%s)", i, len(want), msg.Type)
			}
		}
	}
	check(oldest)
	check(oldest, earlier)
	check(oldest, earlier, emit, reminder, background)
	if err := outbox.HoldRecipient(ctx, -3, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	check(oldest, reminder)
	if _, err := pool.Exec(ctx, "UPDATE outbox_event SET next_attempt_at=now()+interval '10 seconds' WHERE id=$1", reminder); err != nil {
		t.Fatal(err)
	}
	check(oldest, background)
}

func TestOutboxFindsUrgentBehindBusyAndUniqueDestinations(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)
	for _, same := range []bool{false, true} {
		if _, err := pool.Exec(ctx, `INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at)
 SELECT gen_random_uuid(),'test','item','telegram.monthly-digest',jsonb_build_object('chatId',CASE WHEN $1 THEN -1 ELSE -i END), now() - (interval '60 seconds' - i*interval '1 millisecond') FROM generate_series(1,1000) i`, same); err != nil {
			t.Fatal(err)
		}
		urgent, err := outbox.Enqueue(ctx, "test", "item", "telegram.poll-reminder", `{"userId":41}`)
		if err != nil {
			t.Fatal(err)
		}
		for _, limit := range []int{1, 2, 10, 50} {
			batch, err := outbox.Pending(ctx, limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(batch) != limit || batch[0].ID != urgent {
				t.Fatalf("missed reminder behind backlog (limit %d)", limit)
			}
			seen := map[uuid.UUID]bool{}
			for _, msg := range batch {
				if seen[msg.ID] {
					t.Fatal("message selected twice")
				}
				seen[msg.ID] = true
			}
		}
		if _, err := pool.Exec(ctx, "DELETE FROM outbox_event WHERE aggregate_type='test'"); err != nil {
			t.Fatal(err)
		}
	}
}
