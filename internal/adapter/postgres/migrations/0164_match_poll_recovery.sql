-- +goose Up
ALTER TABLE match_poll_attempt ADD COLUMN publication jsonb
    CHECK (publication IS NULL OR (acknowledged_at IS NOT NULL AND jsonb_typeof(publication)='object'));

-- +goose Down
ALTER TABLE match_poll_attempt DROP COLUMN publication;
