-- +goose Up
ALTER TABLE donation_invoice ADD COLUMN checkout_query_id text;

-- +goose Down
ALTER TABLE donation_invoice DROP COLUMN checkout_query_id;
