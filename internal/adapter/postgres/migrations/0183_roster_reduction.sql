-- +goose Up
CREATE TABLE pending_roster_member (
    team_id uuid NOT NULL REFERENCES team(id) ON DELETE CASCADE,
    player_id uuid NOT NULL REFERENCES player(id) ON DELETE CASCADE,
    observed_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (team_id, player_id)
);

-- +goose Down
DROP TABLE pending_roster_member;
