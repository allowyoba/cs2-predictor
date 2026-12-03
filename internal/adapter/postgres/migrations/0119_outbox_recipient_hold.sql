-- +goose Up
CREATE TABLE outbox_recipient_hold (
    destination text PRIMARY KEY,
    until_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE outbox_recipient_hold;
