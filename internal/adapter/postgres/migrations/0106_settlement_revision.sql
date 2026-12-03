-- +goose Up
ALTER TABLE match_settlement ADD COLUMN revision integer NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE match_settlement DROP COLUMN revision;
