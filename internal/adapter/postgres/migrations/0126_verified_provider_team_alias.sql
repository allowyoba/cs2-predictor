-- +goose Up
CREATE TABLE verified_provider_team_alias (
    provider_id smallint NOT NULL REFERENCES data_provider(id),
    game_id smallint NOT NULL REFERENCES game(id),
    external_id varchar(100) NOT NULL,
    canonical_external_id varchar(100) NOT NULL,
    PRIMARY KEY (provider_id, game_id, external_id),
    CHECK (external_id <> canonical_external_id)
);

-- PandaScore lists the same CS2 BetBoom team under both IDs.
INSERT INTO verified_provider_team_alias (provider_id, game_id, external_id, canonical_external_id)
SELECT p.id, g.id, '139564', '133458'
FROM data_provider p CROSS JOIN game g WHERE p.code='PANDASCORE' AND g.code='CS2';

CREATE FUNCTION verified_result_team_order(uuid, uuid, uuid, uuid)
RETURNS integer LANGUAGE sql STABLE STRICT AS $$
WITH identities AS (
	SELECT t.id, ROW(t.provider_id,t.game_id,COALESCE(a.canonical_external_id,t.external_id)) AS identity
	FROM team t LEFT JOIN verified_provider_team_alias a
	  ON (a.provider_id,a.game_id,a.external_id)=(t.provider_id,t.game_id,t.external_id)
	WHERE t.id IN ($1,$2,$3,$4)
)
SELECT CASE
	WHEN a.identity=b.identity OR x.identity=y.identity THEN 0
	WHEN a.identity=x.identity AND b.identity=y.identity THEN 1
	WHEN a.identity=y.identity AND b.identity=x.identity THEN -1
	ELSE 0 END
FROM identities a, identities b, identities x, identities y
WHERE a.id=$1 AND b.id=$2 AND x.id=$3 AND y.id=$4
$$;

-- +goose Down
DROP FUNCTION verified_result_team_order(uuid, uuid, uuid, uuid);
DROP TABLE verified_provider_team_alias;
