-- +goose Up
ALTER TABLE match_snapshot ADD COLUMN retry_at timestamptz;

-- +goose Down
ALTER TABLE match_snapshot DROP COLUMN retry_at;
