-- +goose Up
-- PandaScore reported the PGL Major opponent as 1WIN before the match and THE ONE in the result.
INSERT INTO verified_provider_team_alias (provider_id, game_id, external_id, canonical_external_id)
SELECT p.id, g.id, '139563', '126944'
FROM data_provider p CROSS JOIN game g WHERE p.code='PANDASCORE' AND g.code='CS2'
ON CONFLICT (provider_id, game_id, external_id) DO NOTHING;

-- +goose Down
DELETE FROM verified_provider_team_alias a
USING data_provider p, game g
WHERE a.provider_id=p.id AND a.game_id=g.id AND p.code='PANDASCORE' AND g.code='CS2'
  AND a.external_id='139563' AND a.canonical_external_id='126944';
