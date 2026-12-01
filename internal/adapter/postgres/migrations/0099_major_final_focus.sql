-- +goose Up
ALTER TABLE major_final_setting ADD COLUMN final_focus boolean NOT NULL DEFAULT false;
ALTER TABLE major_final_setting ADD CONSTRAINT major_final_setting_one_layout CHECK (NOT (full_lists AND final_focus));

-- +goose Down
ALTER TABLE major_final_setting DROP COLUMN final_focus;
