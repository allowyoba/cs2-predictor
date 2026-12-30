-- +goose Up
CREATE TABLE roster_refresh (
    game_id smallint PRIMARY KEY REFERENCES game(id),
    last_team uuid NOT NULL,
    next_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE roster_refresh;
