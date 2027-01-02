-- +goose Up
CREATE TABLE cs2_map_refresh (
    match_id uuid PRIMARY KEY REFERENCES esport_match(id) ON DELETE CASCADE,
    match_version bigint NOT NULL,
    token uuid,
    claimed_at timestamptz NOT NULL,
    next_at timestamptz NOT NULL
);
CREATE INDEX cs2_map_refresh_recent ON cs2_map_refresh(claimed_at);

-- +goose Down
DROP TABLE cs2_map_refresh;
