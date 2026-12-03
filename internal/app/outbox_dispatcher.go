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

	"cs2predictor/internal/platform/common"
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
		var groups [][]common.OutboxMessage
		indexByDestination := make(map[int64]int)
		for _, message := range messages {
			destination := deliveryDestination(message.Payload)
			i, exists := indexByDestination[destination]
			if !exists {
				i = len(groups)
				indexByDestination[destination] = i
				groups = append(groups, nil)
			}
			groups[i] = append(groups[i], message)
		}
		var tasks errgroup.Group
		tasks.SetLimit(4)
		for _, group := range groups {
			tasks.Go(func() error {
				for _, message := range group {
					d.dispatchOne(ctx, message)
				}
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

func (d *OutboxDispatcher) dispatchOne(ctx context.Context, message common.OutboxMessage) {
	if !d.shouldDeliverResult(ctx, message) {
		return
	}
	var publisher common.OutboxPublisher
	for _, p := range d.Publishers {
		if p.Supports(message.Type) {
			publisher = p
			break
		}
	}
	if publisher == nil {
		if err := d.Outbox.Failed(ctx, message.ID, message.OccurredAt, "no publisher for "+message.Type); err != nil {
			d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
			d.Log.Error("failed to record outbox failure", "error", err)
			return
		}
		d.Metrics.OutboxEvents.WithLabelValues("unsupported", message.Type).Inc()
		d.Log.Error("no outbox publisher", "eventId", message.ID, "type", message.Type)
		return
	}

	if err := publisher.Publish(common.WithQueuedDelivery(ctx), message); err != nil {
		// "Not now" isn't a failure: the message is fine, the moment is
		// not (a chat's quiet hours). Counting it as an attempt would let
		// a long enough night exhaust the retry budget and lose the
		// message for good.
		var discarded *common.DiscardedError
		if errors.As(err, &discarded) {
			if store, ok := d.Outbox.(common.OutboxDiscarder); ok {
				if discardErr := store.Discard(ctx, message.ID, message.OccurredAt, discarded.Reason); discardErr != nil {
					d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
					d.Log.Error("could not discard outbox message", "error", discardErr)
					return
				}
				d.Metrics.OutboxEvents.WithLabelValues("discarded", message.Type).Inc()
				d.Log.Info("outbox destination unavailable", "eventId", message.ID, "reason", discarded.Reason)
				return
			}
		}
		var deferred *common.DeferredError
		if errors.As(err, &deferred) {
			if deferErr := d.Outbox.Defer(ctx, message.ID, message.OccurredAt, deferred.Until); deferErr != nil {
				d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
				d.Log.Error("could not defer outbox message", "eventId", message.ID, "error", deferErr)
				return
			}
			d.Metrics.OutboxEvents.WithLabelValues("deferred", message.Type).Inc()
			d.Log.Info("outbox message held", "eventId", message.ID, "type", message.Type,
				"until", deferred.Until, "reason", deferred.Reason)
			return
		}
		if saveErr := d.Outbox.Failed(ctx, message.ID, message.OccurredAt, err.Error()); saveErr != nil {
			d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
			d.Log.Error("failed to record outbox failure", "error", saveErr)
			return
		}
		d.Metrics.OutboxEvents.WithLabelValues("failed", message.Type).Inc()
		d.Log.Error("outbox publish failed", "eventId", message.ID, "type", message.Type, "error", err, "attempts", message.Attempts+1)
		// message.Attempts is the value BEFORE this failure's increment
		// (see Outbox.Failed); once it reaches OutboxMaxAttempts, Pending
		// stops returning this message forever — it goes permanently quiet
		// rather than erroring loudly, so that transition needs its own
		// distinct, alertable signal instead of looking identical to every
		// ordinary retryable failure above.
		if message.Attempts+1 >= common.OutboxMaxAttempts {
			d.Metrics.OutboxEvents.WithLabelValues("exhausted", message.Type).Inc()
			d.Log.Error("outbox message exhausted its retry budget, will not be retried again",
				"eventId", message.ID, "type", message.Type, "attempts", message.Attempts+1)
		}
		return
	}
	if err := d.Outbox.Published(ctx, message.ID, message.OccurredAt); err != nil {
		d.Metrics.OutboxEvents.WithLabelValues("persistence_error", message.Type).Inc()
		d.Log.Error("failed to mark outbox message published", "eventId", message.ID, "error", err)
		return
	}
	d.Metrics.OutboxEvents.WithLabelValues("published", message.Type).Inc()
	d.Log.Info("outbox event published", "eventId", message.ID, "type", message.Type)
}
