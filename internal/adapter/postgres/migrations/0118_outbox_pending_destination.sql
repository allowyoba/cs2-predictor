-- +goose Up
CREATE INDEX outbox_pending_destination_idx ON outbox_event ((COALESCE(
    NULLIF(NULLIF(payload->>'chatId', '0'), ''),
    NULLIF(NULLIF(payload->>'chat_id', '0'), ''),
    NULLIF(NULLIF(payload->>'userId', '0'), ''),
    NULLIF(NULLIF(payload->>'user_id', '0'), ''), ''
)))
WHERE published_at IS NULL AND discarded_at IS NULL;

-- +goose Down
DROP INDEX outbox_pending_destination_idx;
