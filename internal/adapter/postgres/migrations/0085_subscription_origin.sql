-- +goose Up
ALTER TABLE event_subscription ADD COLUMN origin text NOT NULL DEFAULT 'LEGACY' CHECK(origin IN ('LEGACY','MANUAL','AUTO'));
ALTER TABLE event_subscription ALTER COLUMN origin SET DEFAULT 'MANUAL';
-- +goose Down
ALTER TABLE event_subscription DROP COLUMN origin;
