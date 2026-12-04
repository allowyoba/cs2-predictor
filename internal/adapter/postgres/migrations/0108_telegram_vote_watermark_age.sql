-- +goose Up
ALTER TABLE telegram_vote_watermark ADD COLUMN observed_at timestamptz NOT NULL DEFAULT now();

UPDATE telegram_vote_watermark w
SET observed_at = LEAST(w.observed_at, p.processed_at)
FROM processed_telegram_update p
WHERE p.update_id = w.update_id AND p.lease_until IS NULL;

-- +goose StatementBegin
CREATE FUNCTION refresh_telegram_vote_watermark_age() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.observed_at := now();
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER refresh_telegram_vote_watermark_age
    BEFORE UPDATE OF update_id ON telegram_vote_watermark
    FOR EACH ROW EXECUTE FUNCTION refresh_telegram_vote_watermark_age();

-- +goose Down
DROP TRIGGER refresh_telegram_vote_watermark_age ON telegram_vote_watermark;
DROP FUNCTION refresh_telegram_vote_watermark_age();
ALTER TABLE telegram_vote_watermark DROP COLUMN observed_at;
