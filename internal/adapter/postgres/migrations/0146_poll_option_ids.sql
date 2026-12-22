-- +goose Up
ALTER TABLE poll_option ADD COLUMN telegram_persistent_id text;
CREATE UNIQUE INDEX poll_option_telegram_id_idx ON poll_option(poll_id,telegram_persistent_id)
 WHERE telegram_persistent_id IS NOT NULL;
ALTER TABLE early_telegram_vote ADD COLUMN telegram_persistent_id text;

-- +goose Down
ALTER TABLE early_telegram_vote DROP COLUMN telegram_persistent_id;
DROP INDEX poll_option_telegram_id_idx;
ALTER TABLE poll_option DROP COLUMN telegram_persistent_id;
