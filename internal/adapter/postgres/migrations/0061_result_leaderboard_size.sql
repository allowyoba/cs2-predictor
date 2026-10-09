-- +goose Up
ALTER TABLE telegram_chat ADD COLUMN result_leaderboard_size integer NOT NULL DEFAULT 0 CHECK (result_leaderboard_size IN (-1, 0, 5, 10, 15));

-- +goose Down
ALTER TABLE telegram_chat DROP COLUMN result_leaderboard_size;
