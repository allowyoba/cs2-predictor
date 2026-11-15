-- +goose Up
CREATE TABLE match_odds_attempt (
    match_id uuid NOT NULL REFERENCES esport_match(id) ON DELETE CASCADE,
    search_window integer NOT NULL,
    bucket_at timestamptz NOT NULL,
    reason text NOT NULL,
    attempts integer NOT NULL DEFAULT 1,
    last_at timestamptz NOT NULL,
    PRIMARY KEY (match_id, search_window, bucket_at, reason)
);

-- +goose Down
DROP TABLE match_odds_attempt;
