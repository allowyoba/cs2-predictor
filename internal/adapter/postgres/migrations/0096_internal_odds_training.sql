-- +goose Up
ALTER TABLE esport_match ADD COLUMN result_observed_at timestamptz;
ALTER TABLE match_map_score ADD COLUMN observed_at timestamptz;
ALTER TABLE poll_odds_snapshot ADD COLUMN trained_before timestamptz;

-- +goose Down
ALTER TABLE poll_odds_snapshot DROP COLUMN trained_before;
ALTER TABLE match_map_score DROP COLUMN observed_at;
ALTER TABLE esport_match DROP COLUMN result_observed_at;
