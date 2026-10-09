-- +goose Up
ALTER TABLE outbox_event ADD COLUMN discarded_at timestamptz;

-- +goose Down
ALTER TABLE outbox_event DROP COLUMN discarded_at;
