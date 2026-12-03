-- +goose Up
ALTER TABLE processed_telegram_update
    ADD COLUMN lease_token uuid,
    ADD COLUMN lease_until timestamptz,
    ADD CONSTRAINT telegram_update_lease_pair CHECK ((lease_token IS NULL) = (lease_until IS NULL));

-- +goose Down
ALTER TABLE processed_telegram_update
    DROP CONSTRAINT telegram_update_lease_pair,
    DROP COLUMN lease_token,
    DROP COLUMN lease_until;
