-- +goose Up
ALTER TABLE telegram_chat ADD COLUMN result_plain_text boolean NOT NULL DEFAULT false;
ALTER TABLE telegram_chat ADD COLUMN match_updates_immediate boolean NOT NULL DEFAULT true;
ALTER TABLE telegram_chat ADD COLUMN ai_benchmark_ranked boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE telegram_chat DROP COLUMN result_plain_text, DROP COLUMN match_updates_immediate, DROP COLUMN ai_benchmark_ranked;
