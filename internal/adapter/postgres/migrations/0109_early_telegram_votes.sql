-- +goose Up
CREATE TABLE early_telegram_vote (
    telegram_poll_id text NOT NULL,
    update_id bigint NOT NULL,
    user_id bigint NOT NULL,
    option_index integer,
    username text,
    display_name text NOT NULL,
    received_at timestamptz NOT NULL,
    PRIMARY KEY (telegram_poll_id, update_id)
);
CREATE INDEX early_telegram_vote_received_at_idx ON early_telegram_vote(received_at);

-- +goose Down
DROP TABLE early_telegram_vote;
