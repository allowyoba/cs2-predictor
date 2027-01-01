-- +goose Up
CREATE TABLE gateway_snapshot (
    name text PRIMARY KEY,
    sampled_at timestamptz NOT NULL,
    payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object')
);

-- +goose Down
DROP TABLE gateway_snapshot;
