-- +goose Up
CREATE TABLE match_result_observation (
    match_id uuid NOT NULL REFERENCES esport_match(id) ON DELETE CASCADE,
    revision bigint NOT NULL CHECK (revision > 0),
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    game_id smallint NOT NULL REFERENCES game(id),
    provider_id smallint NOT NULL REFERENCES data_provider(id),
    event_id uuid NOT NULL,
    first_team_id uuid,
    second_team_id uuid,
    series_kind text NOT NULL,
    series_size integer NOT NULL,
    first_score integer,
    second_score integer,
    PRIMARY KEY (match_id, revision),
    CHECK ((first_score IS NULL) = (second_score IS NULL))
);

-- +goose Down
DROP TABLE match_result_observation;
