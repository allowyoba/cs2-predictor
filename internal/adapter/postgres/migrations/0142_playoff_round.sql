-- +goose Up
ALTER TABLE esport_match
    ADD COLUMN playoff_round varchar(48) NOT NULL DEFAULT '',
    ADD COLUMN playoff_slot smallint NOT NULL DEFAULT 0 CHECK (playoff_slot BETWEEN 0 AND 99);

CREATE INDEX esport_match_playoff_round ON esport_match(event_id, playoff_round)
    WHERE playoff_round <> '';

-- +goose Down
DROP INDEX esport_match_playoff_round;
ALTER TABLE esport_match DROP COLUMN playoff_slot, DROP COLUMN playoff_round;
