//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/platform/common"
)

func TestDiscardPendingEventRecapsIsScopedToOneChat(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)
	event := common.NewEventID()
	chat := common.ChatID{Value: -901}
	eventKey := event.Value.String()
	for _, tc := range []struct {
		aggregate, key, kind, payload string
		published, discard            bool
	}{
		{"EVENT", eventKey, "telegram.event-finished", `{"chatId":-901}`, false, true},
		{"EVENT_CHAT", eventKey + ":-901", "telegram.event-recap-personal", `{"userId":1}`, false, true},
		{"EVENT", eventKey, "telegram.event-finished", `{"chatId":-902}`, false, false},
		{"EVENT_CHAT", eventKey + ":-902", "telegram.event-recap-personal", `{"userId":1}`, false, false},
		{"EVENT", eventKey, "telegram.event-finished", `{"chatId":-901}`, true, false},
		{"EVENT_REPLAY", eventKey, "telegram.event-finished", `{"chatId":-901}`, false, false},
	} {
		id, err := outbox.Enqueue(ctx, tc.aggregate, tc.key, tc.kind, tc.payload)
		if err != nil {
			t.Fatal(err)
		}
		var occurredAt time.Time
		if err := pool.QueryRow(ctx, "SELECT occurred_at FROM outbox_event WHERE id=$1", id).Scan(&occurredAt); err != nil {
			t.Fatal(err)
		}
		if tc.published {
			err = outbox.Published(ctx, id, occurredAt)
		} else {
			err = outbox.Defer(ctx, id, occurredAt, occurredAt.Add(time.Hour))
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := outbox.DiscardPendingEventRecaps(ctx, event, chat); err != nil {
			t.Fatal(err)
		}
		pending, err := outbox.RecapDeliveryPending(ctx, id, occurredAt)
		if err != nil || pending != (!tc.discard && !tc.published) {
			t.Fatalf("%s/%s pending=%v, error=%v", tc.aggregate, tc.key, pending, err)
		}
		var discarded bool
		if err := pool.QueryRow(ctx, "SELECT discarded_at IS NOT NULL FROM outbox_event WHERE id=$1", id).Scan(&discarded); err != nil || discarded != tc.discard {
			t.Fatalf("%s/%s discarded=%v, error=%v", tc.aggregate, tc.key, discarded, err)
		}
	}
}
