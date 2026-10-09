-- +goose Up
ALTER TABLE team_ranking ADD COLUMN previous_global_rank integer;

-- +goose Down
ALTER TABLE team_ranking DROP COLUMN previous_global_rank;
