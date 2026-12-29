-- +goose Up
-- One bot per database. Destination zero represents the bot-wide bucket.
CREATE TABLE telegram_pacing (
    destination bigint PRIMARY KEY,
    next_at timestamptz NOT NULL,
    recent timestamptz[] NOT NULL DEFAULT '{}',
    expires_at timestamptz NOT NULL
);
CREATE INDEX telegram_pacing_expiry ON telegram_pacing(expires_at);

-- +goose StatementBegin
CREATE FUNCTION telegram_reserve(dest bigint, global_step interval, chat_step interval, minute_limit int)
RETURNS bigint LANGUAGE plpgsql AS $$
DECLARE
    t timestamptz;
    available timestamptz;
    local_at timestamptz;
    history timestamptz[];
BEGIN
    INSERT INTO telegram_pacing VALUES (0,'-infinity','{}','infinity') ON CONFLICT DO NOTHING;
    SELECT next_at INTO available FROM telegram_pacing WHERE destination=0 FOR UPDATE;
    t := clock_timestamp();
    IF dest <> 0 THEN
        INSERT INTO telegram_pacing VALUES (dest,'-infinity','{}',t+interval '30 minutes') ON CONFLICT DO NOTHING;
        SELECT next_at,recent INTO local_at,history FROM telegram_pacing WHERE destination=dest FOR UPDATE;
        history := ARRAY(SELECT v FROM unnest(history) AS a(v) WHERE v > t - interval '1 minute' ORDER BY v);
        available := greatest(available,local_at);
        IF cardinality(history) >= minute_limit THEN
            available := greatest(available,history[1]+interval '1 minute');
        END IF;
    END IF;
    IF available > t THEN
        RETURN ceil(extract(epoch FROM available-t)*1000000)::bigint;
    END IF;
    UPDATE telegram_pacing SET next_at=t+global_step WHERE destination=0;
    IF dest <> 0 THEN
        UPDATE telegram_pacing SET next_at=t+chat_step,recent=array_append(history,t),expires_at=t+interval '30 minutes'
        WHERE destination=dest;
    END IF;
    DELETE FROM telegram_pacing WHERE destination IN (
        SELECT destination FROM telegram_pacing WHERE expires_at<t LIMIT 8
    ) AND expires_at<t;
    RETURN 0;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION telegram_reserve(bigint, interval, interval, int);
DROP TABLE telegram_pacing;
