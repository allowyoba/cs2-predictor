-- +goose Up
ALTER TABLE major_final_setting ADD COLUMN full_lists boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE major_final_setting DROP COLUMN full_lists;
