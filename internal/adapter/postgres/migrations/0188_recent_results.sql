-- +goose Up
CREATE INDEX esport_match_recent_result ON esport_match(result_observed_at)
 WHERE status='FINISHED' AND first_score IS NOT NULL AND result_observed_at IS NOT NULL;

-- +goose Down
DROP INDEX esport_match_recent_result;
