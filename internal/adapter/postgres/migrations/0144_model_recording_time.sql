-- +goose Up
-- Existing snapshots do not have a verifiable recording time.
ALTER TABLE poll_internal_odds_snapshot ADD COLUMN recorded_at timestamptz;
ALTER TABLE poll_internal_odds_snapshot ALTER COLUMN recorded_at SET DEFAULT clock_timestamp();

-- +goose Down
ALTER TABLE poll_internal_odds_snapshot DROP COLUMN recorded_at;
