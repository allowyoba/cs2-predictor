-- +goose Up
CREATE INDEX outbox_open_match_poll_idx ON outbox_event(aggregate_id,(payload->>'chatId'))
WHERE event_type='telegram.match-poll' AND published_at IS NULL AND discarded_at IS NULL;

-- +goose Down
DROP INDEX outbox_open_match_poll_idx;
