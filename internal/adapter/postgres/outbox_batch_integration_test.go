//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"testing"
)

func TestOutboxBatchIsAtomicAndPreservesRecipients(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)
	send := func(payloads ...string) error {
		return outbox.EnqueueBatch(ctx, "MATCH_POLL", "test", "telegram.poll-reminder", payloads)
	}
	if err := send(); err != nil {
		t.Fatal(err)
	}
	if err := send(`{"userId":4}`, "broken"); err == nil {
		t.Fatal("accepted invalid payload")
	}
	if err := send(`{"userId":1}`, `{"userId":2}`, `{"userId":3}`); err != nil {
		t.Fatal(err)
	}
	var rows, distinct, ids int
	if err := pool.QueryRow(ctx, `SELECT count(*),count(DISTINCT id),count(DISTINCT payload->>'userId') FROM outbox_event
  WHERE aggregate_type='MATCH_POLL' AND aggregate_id='test' AND event_type='telegram.poll-reminder'`).Scan(&rows, &distinct, &ids); err != nil || rows != 3 || distinct != 3 || ids != 3 {
		t.Fatal("partial or duplicate reminder batch")
	}
}
