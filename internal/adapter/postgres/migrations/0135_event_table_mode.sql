-- +goose Up
ALTER TABLE telegram_chat ADD COLUMN event_table_mode smallint NOT NULL DEFAULT 0
    CHECK (event_table_mode BETWEEN 0 AND 3);

-- +goose Down
ALTER TABLE telegram_chat DROP COLUMN event_table_mode;
