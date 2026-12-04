-- +goose Up
ALTER TABLE esport_match ADD COLUMN poll_deadline_retry_after timestamptz;

-- +goose Down
ALTER TABLE esport_match DROP COLUMN poll_deadline_retry_after;
