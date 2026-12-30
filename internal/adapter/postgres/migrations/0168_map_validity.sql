-- +goose Up
CREATE TABLE withdrawn_map_score (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    match_id uuid NOT NULL REFERENCES esport_match(id) ON DELETE CASCADE,
    position integer NOT NULL,
    name text NOT NULL,
    first_score integer NOT NULL,
    second_score integer NOT NULL,
    observed_at timestamptz,
    withdrawn_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX withdrawn_map_score_match ON withdrawn_map_score(match_id, position, id);

-- +goose Down
DROP TABLE withdrawn_map_score;
