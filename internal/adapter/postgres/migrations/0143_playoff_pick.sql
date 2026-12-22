-- +goose Up
CREATE TABLE playoff_pick (
    user_id bigint NOT NULL REFERENCES telegram_user(id) ON DELETE CASCADE,
    event_id uuid NOT NULL REFERENCES tournament_event(id) ON DELETE CASCADE,
    winner_id uuid NOT NULL REFERENCES team(id),
    other_id uuid NOT NULL REFERENCES team(id),
    picked_at timestamptz NOT NULL,
    deadline timestamptz NOT NULL,
    revision integer NOT NULL CHECK (revision > 0),
    PRIMARY KEY (user_id,event_id),
    CHECK (user_id > 0 AND winner_id <> other_id AND picked_at < deadline)
);
CREATE INDEX playoff_pick_event ON playoff_pick(event_id);

-- +goose Down
DROP TABLE playoff_pick;
