-- +goose Up
CREATE TABLE event_reaction (
    event_id uuid PRIMARY KEY REFERENCES tournament_event(id) ON DELETE CASCADE,
    closing boolean NOT NULL,
    revision bigint GENERATED ALWAYS AS IDENTITY,
    attempts integer NOT NULL DEFAULT 0,
    due_at timestamptz NOT NULL DEFAULT now(),
    dead boolean NOT NULL DEFAULT false
);
CREATE INDEX event_reaction_due ON event_reaction(due_at,event_id) WHERE NOT dead;

-- +goose Down
DROP TABLE event_reaction;
