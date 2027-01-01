-- +goose Up
CREATE TABLE telegram_interaction (
    bot_id bigint NOT NULL,
    actor_id bigint NOT NULL,
    full_at timestamptz NOT NULL,
    PRIMARY KEY (bot_id, actor_id)
);
CREATE INDEX telegram_interaction_expiry ON telegram_interaction(full_at);

-- +goose Down
DROP TABLE telegram_interaction;
