-- +goose Up
-- The current leader is derived from candidates; only an operator's final choice is independent.
ALTER TABLE team_match_request ADD COLUMN resolved_team_id uuid REFERENCES team(id);
UPDATE team_match_request SET resolved_team_id=best_team_id WHERE status<>'pending';
ALTER TABLE team_match_request DROP COLUMN best_team_id, DROP COLUMN best_score;

-- +goose Down
ALTER TABLE team_match_request ADD COLUMN best_team_id uuid REFERENCES team(id), ADD COLUMN best_score integer NOT NULL DEFAULT 0;
UPDATE team_match_request r SET best_team_id=COALESCE(r.resolved_team_id,
 (SELECT c.team_id FROM team_match_candidate c WHERE c.request_id=r.id ORDER BY c.score DESC,c.team_id LIMIT 1)),
 best_score=COALESCE((SELECT max(c.score) FROM team_match_candidate c WHERE c.request_id=r.id),0);
ALTER TABLE team_match_request DROP COLUMN resolved_team_id;
