-- +goose Up
ALTER TABLE processed_telegram_update ADD COLUMN first_received_at timestamptz;

-- +goose Down
ALTER TABLE processed_telegram_update DROP COLUMN first_received_at;
