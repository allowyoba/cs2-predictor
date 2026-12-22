-- +goose Up
CREATE TABLE prematch_venue (
    match_id uuid NOT NULL REFERENCES esport_match(id) ON DELETE CASCADE,
    stage_id uuid NOT NULL REFERENCES event_stage(id) ON DELETE CASCADE,
    venue text NOT NULL CHECK (venue IN ('online','offline','online/offline')),
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (match_id,stage_id,venue)
);

CREATE TABLE team_rank_observation (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    team_id uuid NOT NULL REFERENCES team(id) ON DELETE CASCADE,
    source varchar(32) NOT NULL,
    observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    published_at timestamptz,
    global_rank integer
);
CREATE INDEX team_rank_time ON team_rank_observation(observed_at);
INSERT INTO team_rank_observation (team_id,source,observed_at,published_at,global_rank)
SELECT team_id,source,fetched_at,published_at,global_rank FROM team_ranking;

-- +goose StatementBegin
CREATE FUNCTION observe_team_rank() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='DELETE' THEN
        INSERT INTO team_rank_observation (team_id,source)
        SELECT OLD.team_id,OLD.source WHERE EXISTS (SELECT 1 FROM team WHERE id=OLD.team_id);
    ELSIF TG_OP='INSERT' OR (NEW.published_at,NEW.global_rank) IS DISTINCT FROM (OLD.published_at,OLD.global_rank) THEN
        INSERT INTO team_rank_observation (team_id,source,published_at,global_rank)
        VALUES (NEW.team_id,NEW.source,NEW.published_at,NEW.global_rank);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER observe_team_rank AFTER INSERT OR UPDATE OR DELETE ON team_ranking
FOR EACH ROW EXECUTE FUNCTION observe_team_rank();

-- +goose Down
DROP TRIGGER observe_team_rank ON team_ranking;
DROP FUNCTION observe_team_rank();
DROP TABLE team_rank_observation;
DROP TABLE prematch_venue;
