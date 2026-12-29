-- +goose Up
CREATE TABLE telegram_odds_vote_inbox (
    bot_id bigint NOT NULL CHECK (bot_id > 0),
    update_id bigint NOT NULL,
    poll_id uuid NOT NULL REFERENCES match_poll(id) ON DELETE CASCADE,
    chat_id bigint NOT NULL,
    user_id bigint NOT NULL CHECK (user_id > 0),
    option_index integer NOT NULL CHECK (option_index BETWEEN 0 AND 11),
    username text,
    display_name text NOT NULL,
    received_at timestamptz NOT NULL,
    retry_at timestamptz NOT NULL DEFAULT (now() + interval '10 seconds'),
    PRIMARY KEY (bot_id,update_id)
);
CREATE INDEX telegram_odds_vote_retry ON telegram_odds_vote_inbox(bot_id,retry_at,update_id);

-- +goose Down
DROP TABLE telegram_odds_vote_inbox;
