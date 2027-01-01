-- +goose Up
-- Only newly observed declarations have a trustworthy observation time.
CREATE TABLE roster_revision (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    team_id uuid NOT NULL REFERENCES team(id) ON DELETE CASCADE,
    source text NOT NULL,
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX roster_revision_lookup ON roster_revision(team_id, observed_at DESC, id DESC);
CREATE TABLE roster_revision_member (
    revision_id bigint NOT NULL REFERENCES roster_revision(id) ON DELETE CASCADE,
    player_id uuid NOT NULL,
    PRIMARY KEY (revision_id, player_id)
);

-- +goose Down
DROP TABLE roster_revision_member;
DROP TABLE roster_revision;
