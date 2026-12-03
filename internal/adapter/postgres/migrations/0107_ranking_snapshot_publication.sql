-- +goose Up
ALTER TABLE ranking_snapshot ADD COLUMN published_at timestamptz;

ALTER TABLE ranking_source_channel ADD COLUMN applied_published_at timestamptz;

-- +goose Down
ALTER TABLE ranking_source_channel DROP COLUMN applied_published_at;
ALTER TABLE ranking_snapshot DROP COLUMN published_at;
