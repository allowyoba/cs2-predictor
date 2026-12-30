-- +goose Up
ALTER TABLE match_poll_attempt
    ADD COLUMN telegram_poll_id text,
    ADD COLUMN telegram_message_id bigint,
    ADD COLUMN acknowledged_at timestamptz,
    ADD CONSTRAINT match_poll_receipt_complete CHECK (
        (telegram_poll_id IS NULL AND telegram_message_id IS NULL AND acknowledged_at IS NULL)
        OR (COALESCE(telegram_poll_id, '') <> '' AND COALESCE(telegram_message_id, 0) > 0 AND acknowledged_at IS NOT NULL)
    );

-- +goose Down
ALTER TABLE match_poll_attempt DROP CONSTRAINT match_poll_receipt_complete,
    DROP COLUMN telegram_poll_id, DROP COLUMN telegram_message_id, DROP COLUMN acknowledged_at;
