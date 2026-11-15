-- +goose Up
CREATE TABLE poll_internal_odds_snapshot (
    poll_id uuid PRIMARY KEY REFERENCES match_poll(id) ON DELETE CASCADE,
    snapshot jsonb NOT NULL
);

-- +goose Down
DROP TABLE poll_internal_odds_snapshot;
