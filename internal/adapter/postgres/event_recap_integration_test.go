//go:build integration

package postgres_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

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
		pending, err := outbox.ResultDeliveryPending(ctx, id, occurredAt)
		if err != nil || pending != (!tc.discard && !tc.published) {
			t.Fatalf("%s/%s pending=%v, error=%v", tc.aggregate, tc.key, pending, err)
		}
		var discarded bool
		if err := pool.QueryRow(ctx, "SELECT discarded_at IS NOT NULL FROM outbox_event WHERE id=$1", id).Scan(&discarded); err != nil || discarded != tc.discard {
			t.Fatalf("%s/%s discarded=%v, error=%v", tc.aggregate, tc.key, discarded, err)
		}
	}
}

func TestDiscardPendingMatchResultsPreservesConfirmedAndLegacyGroupMessages(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)
	poll := common.NewPollID()
	aggregateID := poll.Value.String()
	for _, tc := range []struct {
		kind, payload      string
		confirmed, discard bool
	}{
		{"telegram.match-result", `{"baseline":{"awards":{"7":2}}}`, true, false},
		{"telegram.match-result", `{"score":"2:0"}`, false, false},
		{"telegram.match-result", `{"baseline":{"awards":{"7":2}}}`, false, true},
		{"telegram.result-recap", `{"userId":7}`, false, true},
		{"telegram.poll-unpin", `{"chatId":-7}`, false, false},
	} {
		id, err := outbox.Enqueue(ctx, "MATCH_POLL", aggregateID, tc.kind, tc.payload)
		if err != nil {
			t.Fatal(err)
		}
		if tc.confirmed {
			if _, err := pool.Exec(ctx, "INSERT INTO telegram_delivery_receipt(delivery_key,response) VALUES($1,'{}')", id.String()); err != nil {
				t.Fatal(err)
			}
		}
		baseline, err := outbox.DiscardPendingMatchResults(ctx, poll)
		if err != nil {
			t.Fatal(err)
		}
		if tc.kind == "telegram.match-result" && tc.discard {
			if baseline == nil || baseline.Awards[7] != 2 {
				t.Fatalf("missing baseline for superseded match: %+v", baseline)
			}
		} else if baseline != nil {
			t.Fatalf("unexpected baseline for %s: %+v", tc.kind, baseline)
		}
		var discarded bool
		if err := pool.QueryRow(ctx, "SELECT discarded_at IS NOT NULL FROM outbox_event WHERE id=$1", id).Scan(&discarded); err != nil || discarded != tc.discard {
			t.Fatalf("%s discarded=%v, error=%v", tc.kind, discarded, err)
		}
	}
}

func TestOutboxReservesSlotsForRecipientsBehindABusyDestination(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)
	var oldest []uuid.UUID
	for range 8 {
		id, err := outbox.Enqueue(ctx, "EVENT_CHAT", "busy", "telegram.event-recap-personal", `{"userId":901}`)
		if err != nil {
			t.Fatal(err)
		}
		oldest = append(oldest, id)
	}
	otherUser, err := outbox.Enqueue(ctx, "EVENT_CHAT", "small", "telegram.event-recap-personal", `{"userId":902}`)
	if err != nil {
		t.Fatal(err)
	}
	otherChat, err := outbox.Enqueue(ctx, "EVENT", "small", "telegram.event-finished", `{"chatId":-903,"userId":901}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []uuid.UUID{oldest[0], oldest[1], otherUser, otherChat}
	batch, err := outbox.Pending(ctx, len(want))
	if err != nil || len(batch) != len(want) {
		t.Fatalf("batch=%+v, error=%v", batch, err)
	}
	for i, message := range batch {
		if message.ID != want[i] {
			t.Fatalf("batch[%d]=%v, want %v", i, message.ID, want[i])
		}
	}
}

func TestOutboxRecipientHoldCoversNewMessagesAndExpires(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)
	until := time.Now().Add(time.Hour)
	if err := outbox.HoldRecipient(ctx, 42, until); err != nil {
		t.Fatal(err)
	}
	if err := outbox.HoldRecipient(ctx, 42, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	held, err := outbox.Enqueue(ctx, "EVENT_CHAT", "hold", "telegram.event-recap-personal", `{"userId":42}`)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := outbox.Enqueue(ctx, "EVENT_CHAT", "hold", "telegram.event-finished", `{"chatId":-42,"userId":42}`)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := outbox.Pending(ctx, 10)
	if err != nil || len(batch) != 1 || batch[0].ID != ready {
		t.Fatalf("want only unrelated delivery, got %+v: %v", batch, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE outbox_recipient_hold SET until_at=now() WHERE destination='42'"); err != nil {
		t.Fatal(err)
	}
	batch, err = outbox.Pending(ctx, 10)
	if err != nil || len(batch) != 2 || batch[0].ID != held || batch[0].Attempts != 0 {
		t.Fatalf("want released delivery with no spent attempts, got %+v: %v", batch, err)
	}
}

func TestMatchDeliveryReportsScheduledPauseWithoutFailure(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	chat := common.ChatID{Value: -883}
	poll := common.NewPollID()
	_, err := pool.Exec(ctx, `
		INSERT INTO match_poll(id,chat_id,match_id,status,closes_at)
		VALUES($1,$2,$3,'OPEN',now()+interval '1 hour')`, poll.Value, chat.Value, match.ID.Value)
	if err != nil {
		t.Fatal(err)
	}
	outbox := pg.NewOutbox(pool)
	if _, err := outbox.Enqueue(ctx, "MATCH_POLL", poll.Value.String(), "telegram.match-result", `{"chatId":-883,"baseline":{"awards":{"7":2}}}`); err != nil {
		t.Fatal(err)
	}
	if baseline, err := outbox.DiscardPendingMatchResults(ctx, poll); err != nil || baseline == nil {
		t.Fatalf("want superseded result, got %+v: %v", baseline, err)
	}
	if _, err := outbox.Enqueue(ctx, "MATCH_POLL", poll.Value.String(), "telegram.match-result", `{"chatId":-883}`); err != nil {
		t.Fatal(err)
	}
	assertRetry := func(want time.Time) {
		t.Helper()
		delivery, err := outbox.MatchDelivery(ctx, chat, match.ID)
		if err != nil || len(delivery) != 1 {
			t.Fatalf("want one poll, got %+v: %v", delivery, err)
		}
		retry := delivery[0].RetryAt
		if delivery[0].Failed || delivery[0].LastError != "" ||
			(want.IsZero() && retry != nil) || (!want.IsZero() && (retry == nil || !retry.Equal(want))) {
			t.Fatalf("want retry time %v with no failure, got %+v", want, delivery[0])
		}
	}
	assertRetry(time.Time{})
	until := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	if err := outbox.HoldRecipient(ctx, chat.Value, until); err != nil {
		t.Fatal(err)
	}
	assertRetry(until)
}
