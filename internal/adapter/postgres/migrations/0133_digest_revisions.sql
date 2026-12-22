-- +goose Up
ALTER TABLE scheduled_report
    ADD COLUMN digest_from timestamptz,
    ADD COLUMN digest_until timestamptz,
    ADD COLUMN digest_topic bigint,
    ADD COLUMN digest_revision bigint NOT NULL DEFAULT 0,
    ADD COLUMN queued_revision bigint NOT NULL DEFAULT 0;
CREATE INDEX scheduled_digest_pending ON scheduled_report (chat_id, digest_until)
    WHERE digest_revision > queued_revision;

-- +goose StatementBegin
CREATE FUNCTION refresh_settled_digests() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='UPDATE' AND NEW.revision=OLD.revision THEN
        RETURN NULL;
    END IF;
    UPDATE scheduled_report r SET digest_revision=r.digest_revision+1
      FROM match_poll p JOIN esport_match m ON m.id=p.match_id
     WHERE p.id=NEW.poll_id AND r.chat_id=p.chat_id AND r.digest_revision>0
       AND COALESCE(m.actual_started_at,m.scheduled_at)>=r.digest_from
       AND COALESCE(m.actual_started_at,m.scheduled_at)<r.digest_until;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER refresh_settled_digests AFTER INSERT OR UPDATE OF revision ON match_settlement
    FOR EACH ROW EXECUTE FUNCTION refresh_settled_digests();

-- +goose Down
DROP TRIGGER refresh_settled_digests ON match_settlement;
DROP FUNCTION refresh_settled_digests();
DROP INDEX scheduled_digest_pending;
ALTER TABLE scheduled_report DROP COLUMN digest_from, DROP COLUMN digest_until,
    DROP COLUMN digest_topic, DROP COLUMN digest_revision, DROP COLUMN queued_revision;
