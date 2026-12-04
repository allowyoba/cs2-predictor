-- +goose Up
ALTER TABLE chat_menu_message ADD COLUMN cleanup_retry_at timestamptz;
ALTER TABLE private_menu_message ADD COLUMN cleanup_retry_at timestamptz;

-- +goose Down
ALTER TABLE private_menu_message DROP COLUMN cleanup_retry_at;
ALTER TABLE chat_menu_message DROP COLUMN cleanup_retry_at;
