-- +goose Up
ALTER TABLE pending_match_settlement ADD COLUMN enqueued_at timestamptz NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE pending_match_settlement DROP COLUMN enqueued_at;
