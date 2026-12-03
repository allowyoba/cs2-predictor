-- +goose Up
CREATE TEMP TABLE cs2_ranking_candidates ON COMMIT DROP AS
WITH verified(target_external_id, donor_provider, donor_external_id, sources) AS (VALUES
    ('138988', 'RANKING_CATALOG', 'CS2:dendele', ARRAY['HLTV','VALVE_VRS']),
    ('139565', 'PANDASCORE', '133719', ARRAY['HLTV','VALVE_VRS']),
    ('130794', 'RANKING_CATALOG', 'CS2:baks', ARRAY['VALVE_VRS']),
    ('139225', 'RANKING_CATALOG', 'CS2:lfo 7', ARRAY['VALVE_VRS']),
    ('135497', 'RANKING_CATALOG', 'CS2:ww', ARRAY['VALVE_VRS']),
    ('137589', 'RANKING_CATALOG', 'CS2:strael bora', ARRAY['VALVE_VRS']),
    ('139435', 'PANDASCORE', '138963', ARRAY['HLTV','VALVE_VRS']),
    ('139111', 'PANDASCORE', '138027', ARRAY['VALVE_VRS']),
    ('139594', 'PANDASCORE', '139581', ARRAY['HLTV','VALVE_VRS']),
    ('139575', 'PANDASCORE', '137708', ARRAY['HLTV','VALVE_VRS']),
    ('139575', 'RANKING_CATALOG', 'CS2:bet-m', ARRAY['HLTV','VALVE_VRS']),
    ('137357', 'PANDASCORE', '139437', ARRAY['VALVE_VRS'])
)
SELECT dest.id AS target_id, donor.id AS donor_id, unnest(v.sources) AS source
FROM verified v
JOIN team dest ON dest.external_id = v.target_external_id
JOIN data_provider p ON p.id=dest.provider_id AND p.code='PANDASCORE'
JOIN game g ON g.id=dest.game_id AND g.code='CS2'
JOIN team donor ON donor.external_id=v.donor_external_id AND donor.game_id=dest.game_id
JOIN data_provider dp ON dp.id=donor.provider_id AND dp.code=v.donor_provider;

-- Only move an identity when the verified team and source identify one row.
CREATE TEMP TABLE cs2_ranking_merges ON COMMIT DROP AS
SELECT c.*, i.external_id
FROM cs2_ranking_candidates c
JOIN team_external_identity i ON i.team_id = c.donor_id AND i.provider = c.source
WHERE NOT EXISTS (
    SELECT 1 FROM team_external_identity other
    WHERE other.team_id = c.donor_id AND other.provider = c.source
      AND other.external_id <> i.external_id
);

CREATE TEMP TABLE cs2_ranking_winners ON COMMIT DROP AS
SELECT DISTINCT ON (m.target_id,m.source) m.*
FROM cs2_ranking_merges m
JOIN team_ranking r ON r.team_id=m.donor_id AND r.source=m.source
LEFT JOIN team_ranking existing ON existing.team_id=m.target_id AND existing.source=m.source
WHERE existing.team_id IS NULL OR r.published_at>existing.published_at
ORDER BY m.target_id,m.source,r.published_at DESC,r.fetched_at DESC,m.donor_id;

DELETE FROM team_ranking r USING cs2_ranking_winners m
WHERE r.team_id=m.target_id AND r.source=m.source;

INSERT INTO team_ranking(team_id,source,global_rank,regional_rank,region,points,published_at,fetched_at,previous_global_rank)
SELECT m.target_id,r.source,r.global_rank,r.regional_rank,r.region,r.points,r.published_at,r.fetched_at,r.previous_global_rank
FROM cs2_ranking_winners m JOIN team_ranking r ON r.team_id=m.donor_id AND r.source=m.source;

INSERT INTO team_ranking_player(team_id,source,position,player)
SELECT m.target_id,r.source,r.position,r.player
FROM cs2_ranking_winners m JOIN team_ranking_player r ON r.team_id=m.donor_id AND r.source=m.source;

INSERT INTO team_alias(team_id,alias,normalized_alias)
SELECT DISTINCT m.target_id,i.external_name,regexp_replace(lower(trim(i.external_name)),'\s+',' ','g')
FROM cs2_ranking_merges m JOIN team_external_identity i ON i.team_id=m.donor_id AND i.provider=m.source AND i.external_id=m.external_id
ON CONFLICT DO NOTHING;

UPDATE team_external_identity i SET team_id=m.target_id,confidence='manual',last_verified_at=now()
FROM cs2_ranking_merges m WHERE i.team_id=m.donor_id AND i.provider=m.source AND i.external_id=m.external_id;

DELETE FROM team_ranking r USING cs2_ranking_merges m
WHERE r.team_id=m.donor_id AND r.source=m.source;

-- +goose Down
-- Verified identity corrections survive rollback.
SELECT 1;
