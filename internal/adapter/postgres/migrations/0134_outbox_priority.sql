-- +goose Up
CREATE INDEX outbox_pending_fifo_idx ON outbox_event(occurred_at,id)
 WHERE published_at IS NULL AND discarded_at IS NULL;
CREATE INDEX outbox_pending_urgent_idx ON outbox_event(occurred_at,id)
 WHERE published_at IS NULL AND discarded_at IS NULL
 AND event_type IN ('telegram.poll-reminder','telegram.match-result','telegram.event-eve','telegram.admin-alert');

CREATE INDEX outbox_pending_recipient_fifo_idx ON outbox_event ((COALESCE(
    NULLIF(NULLIF(payload->>'chatId', '0'), ''),
    NULLIF(NULLIF(payload->>'chat_id', '0'), ''),
    NULLIF(NULLIF(payload->>'userId', '0'), ''),
    NULLIF(NULLIF(payload->>'user_id', '0'), ''), ''
)),occurred_at,id)
WHERE published_at IS NULL AND discarded_at IS NULL;

DROP INDEX outbox_pending_destination_idx;

-- +goose Down
CREATE INDEX outbox_pending_destination_idx ON outbox_event ((COALESCE(
    NULLIF(NULLIF(payload->>'chatId', '0'), ''),
    NULLIF(NULLIF(payload->>'chat_id', '0'), ''),
    NULLIF(NULLIF(payload->>'userId', '0'), ''),
    NULLIF(NULLIF(payload->>'user_id', '0'), ''), ''
)))
WHERE published_at IS NULL AND discarded_at IS NULL;

DROP INDEX outbox_pending_recipient_fifo_idx;
DROP INDEX outbox_pending_urgent_idx;
DROP INDEX outbox_pending_fifo_idx;
