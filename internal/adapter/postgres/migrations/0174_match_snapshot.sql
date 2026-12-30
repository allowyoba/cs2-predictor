-- +goose Up
CREATE TABLE match_snapshot (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    revision bigint NOT NULL DEFAULT 0,
    next_at timestamptz NOT NULL DEFAULT now(),
    payload bytea,
    queued_at timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    abandoned_at timestamptz,
    abandoned bigint NOT NULL DEFAULT 0
);


-- +goose Down
DROP TABLE match_snapshot;
