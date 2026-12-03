-- +goose Up
ALTER TABLE event_chat_completion ADD COLUMN stats_hash text;

-- +goose Down
ALTER TABLE event_chat_completion DROP COLUMN stats_hash;
