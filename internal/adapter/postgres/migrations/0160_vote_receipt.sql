-- +goose Up
CREATE TABLE telegram_vote_receipt (
    bot_id bigint NOT NULL CHECK (bot_id > 0),
    update_id bigint NOT NULL,
    received_at timestamptz NOT NULL,
    PRIMARY KEY (bot_id, update_id)
);
CREATE INDEX telegram_vote_receipt_age ON telegram_vote_receipt(received_at);

-- +goose Down
DROP TABLE telegram_vote_receipt;
