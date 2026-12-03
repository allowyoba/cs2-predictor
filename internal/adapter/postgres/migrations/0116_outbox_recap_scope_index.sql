-- +goose Up
CREATE INDEX outbox_pending_recap_scope_idx ON outbox_event(aggregate_type, aggregate_id, event_type)
WHERE published_at IS NULL AND discarded_at IS NULL
  AND event_type IN ('telegram.event-finished','telegram.event-recap-personal');

-- +goose Down
DROP INDEX outbox_pending_recap_scope_idx;
