-- +goose Up
CREATE INDEX team_game_lower_name_idx ON team(game_id, lower(name));

-- +goose Down
DROP INDEX team_game_lower_name_idx;
