-- +goose Up
ALTER TABLE shadow_request ADD COLUMN account_check boolean NOT NULL DEFAULT false;
ALTER TABLE shadow_catalog_observation ADD COLUMN winner_lines jsonb;
-- +goose Down
ALTER TABLE shadow_catalog_observation DROP COLUMN winner_lines;
ALTER TABLE shadow_request DROP COLUMN account_check;
