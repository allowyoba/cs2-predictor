-- +goose Up
CREATE TEMP TABLE nip_ranking_move ON COMMIT DROP AS
SELECT match_team.id AS target_id, ranking_team.id AS source_id, i.provider AS source
FROM team match_team
JOIN data_provider match_provider ON match_provider.id = match_team.provider_id
JOIN game g ON g.id = match_team.game_id
JOIN team ranking_team ON ranking_team.game_id = match_team.game_id
JOIN data_provider ranking_provider ON ranking_provider.id = ranking_team.provider_id
JOIN team_external_identity i ON i.team_id = ranking_team.id
WHERE g.code = 'CS2'
  AND match_provider.code = 'PANDASCORE' AND match_team.external_id = '3218'
  AND ranking_provider.code = 'RANKING_CATALOG' AND ranking_team.external_id = 'CS2:ninjas in pyjamas'
  AND i.provider IN ('HLTV', 'VALVE_VRS') AND i.external_id = 'ninjas in pyjamas';

CREATE TEMP TABLE nip_ranking_replace ON COMMIT DROP AS
SELECT m.*
FROM nip_ranking_move m
JOIN team_ranking r ON r.team_id = m.source_id AND r.source = m.source
LEFT JOIN team_ranking current ON current.team_id = m.target_id AND current.source = m.source
WHERE current.team_id IS NULL OR r.published_at > current.published_at;

DELETE FROM team_ranking r USING nip_ranking_replace m
WHERE r.team_id = m.target_id AND r.source = m.source;

INSERT INTO team_ranking(team_id, source, global_rank, regional_rank, region, points, published_at, fetched_at, previous_global_rank)
SELECT m.target_id, r.source, r.global_rank, r.regional_rank, r.region, r.points, r.published_at, r.fetched_at, r.previous_global_rank
FROM nip_ranking_replace m JOIN team_ranking r ON r.team_id = m.source_id AND r.source = m.source;

INSERT INTO team_ranking_player(team_id, source, position, player)
SELECT m.target_id, p.source, p.position, p.player
FROM nip_ranking_replace m JOIN team_ranking_player p ON p.team_id = m.source_id AND p.source = m.source;

INSERT INTO team_alias(team_id, alias, normalized_alias)
SELECT DISTINCT target_id, 'Ninjas in Pyjamas', 'ninjas in pyjamas' FROM nip_ranking_move
ON CONFLICT DO NOTHING;

UPDATE team_external_identity i SET team_id = m.target_id, confidence = 'manual', last_verified_at = now()
FROM nip_ranking_move m
WHERE i.team_id = m.source_id AND i.provider = m.source AND i.external_id = 'ninjas in pyjamas';

DELETE FROM team_ranking r USING nip_ranking_move m
WHERE r.team_id = m.source_id AND r.source = m.source;

-- +goose Down
-- The verified identity remains valid on rollback.
SELECT 1;
