-- +goose Up
ALTER TABLE tournament_event ADD COLUMN match_snapshot_incomplete boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE tournament_event DROP COLUMN match_snapshot_incomplete;
