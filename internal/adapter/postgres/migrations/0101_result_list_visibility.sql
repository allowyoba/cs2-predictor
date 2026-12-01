-- +goose Up
ALTER TABLE telegram_chat ADD COLUMN result_list_visibility smallint NOT NULL DEFAULT 0
    CHECK (result_list_visibility BETWEEN 0 AND 2);

-- +goose Down
ALTER TABLE telegram_chat DROP COLUMN result_list_visibility;
