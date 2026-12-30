-- +goose Up
CREATE TABLE match_game_observation (
    match_id uuid NOT NULL,
    result_revision bigint NOT NULL,
    position integer NOT NULL CHECK (position>0),
    revision bigint NOT NULL CHECK (revision>0),
    external_id text NOT NULL,
    winner_team_id uuid NOT NULL,
    duration_seconds bigint CHECK (duration_seconds>0),
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (match_id,result_revision,position,revision),
    FOREIGN KEY (match_id,result_revision) REFERENCES match_result_observation(match_id,revision) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE match_game_observation;
