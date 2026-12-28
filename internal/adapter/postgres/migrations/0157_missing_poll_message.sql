-- +goose Up
ALTER TABLE match_poll ADD COLUMN telegram_message_missing boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE match_poll DROP COLUMN telegram_message_missing;
