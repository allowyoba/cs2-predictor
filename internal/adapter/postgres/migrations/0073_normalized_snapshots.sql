-- +goose Up
CREATE TABLE poll_odds_snapshot (
    poll_id uuid PRIMARY KEY REFERENCES match_poll(id) ON DELETE CASCADE,
    fixture_id text NOT NULL CHECK (fixture_id <> ''),
    bookmaker text NOT NULL CHECK (bookmaker <> ''),
    format_kind text NOT NULL CHECK (format_kind IN ('BEST_OF','FIRST_TO','FIXED_MAPS')),
    format_size integer NOT NULL CHECK (format_size > 0)
);
CREATE TABLE poll_option_odds (
    poll_id uuid NOT NULL REFERENCES poll_odds_snapshot(poll_id) ON DELETE CASCADE,
    option_index integer NOT NULL,
    price_cents integer NOT NULL CHECK (price_cents > 100 AND price_cents <= 10000000),
    PRIMARY KEY (poll_id,option_index),
    FOREIGN KEY (poll_id,option_index) REFERENCES poll_option(poll_id,option_index) ON DELETE CASCADE
);
INSERT INTO poll_odds_snapshot(poll_id,fixture_id,bookmaker,format_kind,format_size)
SELECT id,odds_snapshot->>'fixtureId',odds_snapshot->>'bookmaker',
       odds_snapshot->>'formatKind',(odds_snapshot->>'formatSize')::integer
FROM match_poll WHERE odds_snapshot IS NOT NULL AND odds_snapshot <> 'null'::jsonb;
INSERT INTO poll_option_odds(poll_id,option_index,price_cents)
SELECT o.poll_id,o.option_index,(p.odds_snapshot->'prices'->>(o.first_score::text||':'||o.second_score::text))::integer
FROM poll_option o JOIN match_poll p ON p.id=o.poll_id JOIN poll_odds_snapshot s ON s.poll_id=p.id;
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM poll_odds_snapshot s WHERE
 (SELECT count(*) FROM poll_option o WHERE o.poll_id=s.poll_id)<2 OR
 (SELECT count(*) FROM poll_option o WHERE o.poll_id=s.poll_id)<>(SELECT count(*) FROM poll_option_odds p WHERE p.poll_id=s.poll_id)) THEN
 RAISE EXCEPTION 'legacy poll has incomplete odds' USING ERRCODE='23514';
 END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE match_poll DROP COLUMN odds_snapshot;

-- A priced poll must have a price for every option at transaction commit.
-- +goose StatementBegin
CREATE FUNCTION check_complete_poll_odds() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE target uuid; options_count integer; prices_count integer;
BEGIN
    FOR target IN SELECT DISTINCT id FROM unnest(ARRAY[NEW.poll_id,OLD.poll_id]) AS p(id) WHERE id IS NOT NULL LOOP
    IF EXISTS(SELECT 1 FROM poll_odds_snapshot WHERE poll_id=target) THEN
        SELECT count(*) INTO options_count FROM poll_option WHERE poll_id=target;
        SELECT count(*) INTO prices_count FROM poll_option_odds WHERE poll_id=target;
        IF options_count < 2 OR options_count <> prices_count THEN
            RAISE EXCEPTION 'incomplete odds for poll %',target USING ERRCODE='23514';
        END IF;
    END IF;
    END LOOP;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER complete_snapshot AFTER INSERT OR UPDATE ON poll_odds_snapshot
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_complete_poll_odds();
CREATE CONSTRAINT TRIGGER complete_prices AFTER INSERT OR UPDATE OR DELETE ON poll_option_odds
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_complete_poll_odds();
CREATE CONSTRAINT TRIGGER complete_options AFTER INSERT OR UPDATE OR DELETE ON poll_option
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION check_complete_poll_odds();

CREATE TABLE match_map_score (
    match_id uuid NOT NULL REFERENCES esport_match(id) ON DELETE CASCADE,
    position integer NOT NULL CHECK (position > 0),
    name text NOT NULL DEFAULT '',
    first_score integer NOT NULL CHECK (first_score >= 0),
    second_score integer NOT NULL CHECK (second_score >= 0),
    PRIMARY KEY(match_id,position)
);
INSERT INTO match_map_score(match_id,position,name,first_score,second_score)
SELECT m.id,(s->>'position')::integer,COALESCE(s->>'name',''),(s->>'first')::integer,(s->>'second')::integer
FROM esport_match m CROSS JOIN LATERAL jsonb_array_elements(m.map_scores) s
WHERE jsonb_typeof(m.map_scores)='array';
ALTER TABLE esport_match DROP COLUMN map_scores;

CREATE TABLE moderator_invitation_permission (
    token varchar(40) NOT NULL REFERENCES moderator_invitation(token) ON DELETE CASCADE,
    permission varchar(40) NOT NULL CHECK (permission <> ''),
    PRIMARY KEY(token,permission)
);
INSERT INTO moderator_invitation_permission(token,permission)
SELECT i.token,p FROM moderator_invitation i CROSS JOIN LATERAL unnest(string_to_array(i.permissions,',')) p
WHERE p<>'' ON CONFLICT DO NOTHING;
ALTER TABLE moderator_invitation DROP COLUMN permissions;

-- This was a JSON encoding of TeamRanking itself, not an external audit record.
ALTER TABLE team_ranking DROP COLUMN raw_payload;

-- +goose Down
ALTER TABLE team_ranking ADD COLUMN raw_payload jsonb;
ALTER TABLE moderator_invitation ADD COLUMN permissions varchar(200) NOT NULL DEFAULT '';
UPDATE moderator_invitation i SET permissions=COALESCE((SELECT string_agg(permission,',' ORDER BY permission)
FROM moderator_invitation_permission p WHERE p.token=i.token),'');
ALTER TABLE moderator_invitation ALTER COLUMN permissions DROP DEFAULT;
DROP TABLE moderator_invitation_permission;
ALTER TABLE esport_match ADD COLUMN map_scores jsonb;
UPDATE esport_match m SET map_scores=(SELECT jsonb_agg(jsonb_build_object('position',position,'name',name,'first',first_score,'second',second_score) ORDER BY position)
FROM match_map_score s WHERE s.match_id=m.id);
DROP TABLE match_map_score;
ALTER TABLE match_poll ADD COLUMN odds_snapshot jsonb;
UPDATE match_poll p SET odds_snapshot=jsonb_build_object('fixtureId',s.fixture_id,'bookmaker',s.bookmaker,'formatKind',s.format_kind,'formatSize',s.format_size,
'prices',(SELECT jsonb_object_agg(o.first_score::text||':'||o.second_score::text,r.price_cents) FROM poll_option_odds r JOIN poll_option o USING(poll_id,option_index) WHERE r.poll_id=p.id))
FROM poll_odds_snapshot s WHERE s.poll_id=p.id;
DROP TRIGGER complete_options ON poll_option;
DROP TABLE poll_option_odds;
DROP TABLE poll_odds_snapshot;
DROP FUNCTION check_complete_poll_odds();
