-- +goose Up
ALTER TABLE esport_match ADD COLUMN deadline_revision bigint NOT NULL DEFAULT 0;
CREATE TABLE deadline_response (
    match_id uuid PRIMARY KEY REFERENCES esport_match(id) ON DELETE CASCADE,
    revision bigint NOT NULL,
    match_version bigint NOT NULL,
    deadline timestamptz NOT NULL,
    observed_at timestamptz NOT NULL,
    payload bytea NOT NULL,
    attempts smallint NOT NULL DEFAULT 0,
    available_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE deadline_response;
ALTER TABLE esport_match DROP COLUMN deadline_revision;
