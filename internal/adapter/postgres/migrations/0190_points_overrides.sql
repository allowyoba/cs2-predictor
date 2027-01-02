-- +goose Up
CREATE TABLE chat_points_override (
    chat_id bigint NOT NULL REFERENCES telegram_chat(id) ON DELETE CASCADE,
    game_id smallint NOT NULL REFERENCES game(id),
    event_id uuid REFERENCES tournament_event(id) ON DELETE CASCADE,
    points_mode text NOT NULL CHECK (points_mode IN ('current','distance','exact','series')),
    UNIQUE NULLS NOT DISTINCT (chat_id,game_id,event_id)
);

-- +goose Down
DROP TABLE chat_points_override;
