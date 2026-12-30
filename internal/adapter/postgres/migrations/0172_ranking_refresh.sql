-- +goose Up
CREATE TABLE ranking_refresh (
    job text PRIMARY KEY,
    revision bigint NOT NULL,
    next_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE ranking_refresh;
