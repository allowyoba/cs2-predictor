-- +goose Up
CREATE TABLE game_bot_identity (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    bot_id bigint NOT NULL CHECK (bot_id > 0)
);

-- +goose Down
DROP TABLE game_bot_identity;
