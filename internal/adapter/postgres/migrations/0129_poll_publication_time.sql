-- +goose Up
ALTER TABLE match_poll ADD COLUMN published_at timestamptz;
CREATE INDEX match_poll_published_at_idx ON match_poll(published_at) WHERE published_at IS NOT NULL;

-- +goose Down
ALTER TABLE match_poll DROP COLUMN published_at;
