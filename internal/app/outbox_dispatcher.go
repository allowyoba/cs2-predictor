package app

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"cybersport-predictor/internal/platform/common"
)

// OutboxDispatcher routes pending messages to the publisher for their type. A missing
// publisher counts as a failure.
//
// Publish and Published aren't atomic: a crash between them can replay delivery. This
// is at-least-once delivery, so publishers must tolerate duplicates where possible.
type OutboxDispatcher struct {
	Outbox     common.Outbox
	Publishers []common.OutboxPublisher
	Lock       common.ClusterLock
	BatchSize  int
	Metrics    *Metrics
	Log        *slog.Logger
}

func (d *OutboxDispatcher) Dispatch(ctx context.Context) {
	_, err := d.Lock.Execute(ctx, "cs2predictor:outbox", func(ctx context.Context) error {
		messages, err := d.Outbox.Pending(ctx, d.BatchSize)
		if err != nil {
			return err
		}
		type recipientGroup struct {
			destination int64
			messages    []common.OutboxMessage
		}
		var groups []recipientGroup
		indexByDestination := make(map[int64]int)
		for _, message := range messages {
			destination := deliveryDestination(message.Payload)
			i, exists := indexByDestination[destination]
			if !exists {
				i = len(groups)
				indexByDestination[destination] = i
				groups = append(groups, recipientGroup{destination: destination})
			}
			groups[i].messages = append(groups[i].messages, message)
		}
		var tasks errgroup.Group
		tasks.SetLimit(4)
		for _, group := range groups {
			tasks.Go(func() error {
				d.dispatchRecipient(ctx, group.destination, group.messages)
				return nil
			})
		}
		_ = tasks.Wait()
		return nil
	})
	if err != nil {
		d.Log.Error("outbox dispatch failed", "error", err)
	}
}

func deliveryDestination(payload string) int64 {
	var destination struct {
		ChatID       jsontext.Value `json:"chatId"`
		LegacyChatID jsontext.Value `json:"chat_id"`
		UserID       jsontext.Value `json:"userId"`
		LegacyUserID jsontext.Value `json:"user_id"`
	}
	if err := json.UnmarshalRead(strings.NewReader(payload), &destination); err != nil {
		return 0
	}
	for _, value := range []jsontext.Value{destination.ChatID, destination.LegacyChatID, destination.UserID, destination.LegacyUserID} {
		if id, err := strconv.ParseInt(strings.Trim(string(value), `"`), 10, 64); err == nil && id != 0 {
			return id
		}
	}
	return 0
}

func (d *OutboxDispatcher) shouldDeliverResult(ctx context.Context, message common.OutboxMessage) bool {
	switch message.Type {
	case "telegram.event-finished", "telegram.event-recap-personal", "telegram.match-result", "telegram.result-recap":
	default:
		return true
	}
	store, ok := d.Outbox.(interface {
		ResultDeliveryPending(context.Context, uuid.UUID, time.Time) (bool, error)
	})
	if !ok {
		return true
	}
	pending, err := store.ResultDeliveryPending(ctx, message.ID, message.OccurredAt)
	if err != nil {
		d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
		d.Log.Error("could not check result delivery eligibility", "eventId", message.ID, "error", err)
		return false
	}
	return pending
}

func (d *OutboxDispatcher) dispatchRecipient(ctx context.Context, destination int64, messages []common.OutboxMessage) {
	var hold *common.DeferredError
	for _, message := range messages {
		if ctx.Err() != nil {
			return
		}
		if hold != nil && time.Now().Before(hold.Until) {
			d.deferDelivery(ctx, message, hold)
			continue
		}
		deferred := d.dispatchOne(ctx, message)
		if deferred == nil {
			continue
		}
		if destination != 0 && deferred.HoldRecipient {
			hold = deferred
		}
		d.persistDeferral(ctx, destination, message, deferred)
	}
}

func (d *OutboxDispatcher) persistDeferral(ctx context.Context, destination int64, message common.OutboxMessage, deferred *common.DeferredError) {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if destination != 0 && deferred.HoldRecipient {
		if store, ok := d.Outbox.(interface {
			HoldRecipient(context.Context, int64, time.Time) error
		}); ok {
			if err := store.HoldRecipient(saveCtx, destination, deferred.Until); err != nil {
				d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
				d.Log.Error("could not hold outbox recipient", "destination", destination, "error", err)
			}
		}
	}
	d.deferDelivery(saveCtx, message, deferred)
}

func (d *OutboxDispatcher) deferDelivery(ctx context.Context, message common.OutboxMessage, deferred *common.DeferredError) {
	if err := d.Outbox.Defer(ctx, message.ID, message.OccurredAt, deferred.Until); err != nil {
		d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
		d.Log.Error("could not defer outbox message", "eventId", message.ID, "error", err)
		return
	}
	d.Metrics.OutboxEvents.WithLabelValues("deferred", message.Type).Inc()
	d.Log.Info("outbox message held", "eventId", message.ID, "type", message.Type,
		"until", deferred.Until, "reason", deferred.Reason)
}

func (d *OutboxDispatcher) recordExhausted(message common.OutboxMessage) {
	if message.Attempts+1 >= common.OutboxMaxAttempts {
		d.Metrics.OutboxEvents.WithLabelValues("exhausted", message.Type).Inc()
		d.Log.Error("outbox message exhausted its retry budget, will not be retried again",
			"eventId", message.ID, "type", message.Type, "attempts", message.Attempts+1)
	}
}

func (d *OutboxDispatcher) recapAwaitingSettlement(ctx context.Context, message common.OutboxMessage) (bool, error) {
	if message.Type != "telegram.event-finished" && message.Type != "telegram.event-recap-personal" {
		return false, nil
	}
	if store, ok := d.Outbox.(interface {
		EventRecapAwaitingSettlement(context.Context, uuid.UUID, time.Time) (bool, error)
	}); ok {
		return store.EventRecapAwaitingSettlement(ctx, message.ID, message.OccurredAt)
	}
	return false, nil
}

func (d *OutboxDispatcher) dispatchOne(ctx context.Context, message common.OutboxMessage) *common.DeferredError {
	waiting, err := d.recapAwaitingSettlement(ctx, message)
	if err != nil {
		d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
		d.Log.Error("could not check tournament recap readiness", "eventId", message.ID, "error", err)
		return nil
	}
	if waiting {
		return &common.DeferredError{Until: time.Now().Add(time.Minute), Reason: "tournament settlement pending"}
	}
	if !d.shouldDeliverResult(ctx, message) {
		return nil
	}
	return d.publishOne(ctx, message)
}

func (d *OutboxDispatcher) publishOne(ctx context.Context, message common.OutboxMessage) *common.DeferredError {
	var publisher common.OutboxPublisher
	for _, p := range d.Publishers {
		if p.Supports(message.Type) {
			publisher = p
			break
		}
	}
	if publisher == nil {
		if err := d.Outbox.Failed(ctx, message.ID, message.OccurredAt, "unsupported"); err != nil {
			d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
			d.Log.Error("failed to record outbox failure", "error", err)
			return nil
		}
		d.Metrics.OutboxEvents.WithLabelValues("unsupported", message.Type).Inc()
		d.Log.Error("no outbox publisher", "eventId", message.ID, "type", message.Type)
		d.recordExhausted(message)
		return nil
	}

	if err := publisher.Publish(common.WithQueuedDelivery(ctx), message); err != nil {
		// "Not now" isn't a failure: the message is fine, the moment is
		// not (a chat's quiet hours). Counting it as an attempt would let
		// a long enough night exhaust the retry budget and lose the
		// message for good.
		var discarded *common.DiscardedError
		if errors.As(err, &discarded) {
			if store, ok := d.Outbox.(common.OutboxDiscarder); ok {
				if discardErr := store.Discard(ctx, message.ID, message.OccurredAt, common.FailureCategory(discarded.Reason)); discardErr != nil {
					d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
					d.Log.Error("could not discard outbox message", "error", discardErr)
					return nil
				}
				d.Metrics.OutboxEvents.WithLabelValues("discarded", message.Type).Inc()
				d.Log.Info("outbox destination unavailable", "eventId", message.ID, "reason", common.FailureCategory(discarded.Reason))
				return nil
			}
		}
		var deferred *common.DeferredError
		if errors.As(err, &deferred) {
			return deferred
		}
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}
		if saveErr := d.Outbox.Failed(ctx, message.ID, message.OccurredAt, common.OperationalFailure(err)); saveErr != nil {
			d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
			d.Log.Error("failed to record outbox failure", "error", saveErr)
			return nil
		}
		d.Metrics.OutboxEvents.WithLabelValues("failed", message.Type).Inc()
		d.Log.Error("outbox publish failed", "eventId", message.ID, "type", message.Type, "error", err, "attempts", message.Attempts+1)
		d.recordExhausted(message)
		return nil
	}
	// A completed send still needs acknowledgment during shutdown.
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := d.Outbox.Published(ackCtx, message.ID, message.OccurredAt); err != nil {
		d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
		d.Log.Error("failed to mark outbox message published", "eventId", message.ID, "error", err)
		return nil
	}
	d.Metrics.OutboxEvents.WithLabelValues("published", message.Type).Inc()
	d.Log.Info("outbox event published", "eventId", message.ID, "type", message.Type)
	return nil
}
