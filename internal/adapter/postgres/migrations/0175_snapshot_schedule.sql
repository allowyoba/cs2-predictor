-- +goose Up
ALTER TABLE match_snapshot
    ADD COLUMN regular_at timestamptz,
    ADD COLUMN full_at timestamptz,
    ADD COLUMN full_started boolean NOT NULL DEFAULT false,
    ADD COLUMN retry_events uuid[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE match_snapshot DROP COLUMN regular_at, DROP COLUMN full_at,
    DROP COLUMN full_started, DROP COLUMN retry_events;
