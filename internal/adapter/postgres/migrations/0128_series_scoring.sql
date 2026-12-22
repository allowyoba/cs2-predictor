-- +goose Up
ALTER TABLE telegram_chat DROP CONSTRAINT telegram_chat_points_mode_check,
 ADD CONSTRAINT telegram_chat_points_mode_check CHECK (points_mode IN ('current', 'distance', 'exact', 'series'));
ALTER TABLE match_poll DROP CONSTRAINT match_poll_points_mode_check,
 ADD CONSTRAINT match_poll_points_mode_check CHECK (points_mode IN ('current', 'distance', 'exact', 'series'));
-- +goose Down
ALTER TABLE telegram_chat DROP CONSTRAINT telegram_chat_points_mode_check,
 ADD CONSTRAINT telegram_chat_points_mode_check CHECK (points_mode IN ('current', 'distance', 'exact'));
ALTER TABLE match_poll DROP CONSTRAINT match_poll_points_mode_check,
 ADD CONSTRAINT match_poll_points_mode_check CHECK (points_mode IN ('current', 'distance', 'exact'));
