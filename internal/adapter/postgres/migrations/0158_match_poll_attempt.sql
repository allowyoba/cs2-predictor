-- +goose Up
-- The independent insert must not request a key-share lock on the locked draft.
CREATE TABLE match_poll_attempt (
    poll_id uuid PRIMARY KEY,
    token uuid NOT NULL DEFAULT gen_random_uuid(),
    attempted_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- +goose Down
DROP TABLE match_poll_attempt;
