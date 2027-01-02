-- +goose Up
ALTER TABLE odds_prediction_vote ADD COLUMN telegram_update_id bigint;
ALTER TABLE odds_vote_revision ADD COLUMN telegram_update_id bigint;

-- +goose Down
ALTER TABLE odds_vote_revision DROP COLUMN telegram_update_id;
ALTER TABLE odds_prediction_vote DROP COLUMN telegram_update_id;
