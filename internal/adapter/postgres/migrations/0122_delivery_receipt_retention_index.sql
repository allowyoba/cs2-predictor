-- +goose Up
CREATE INDEX telegram_delivery_receipt_created_at_idx ON telegram_delivery_receipt(created_at);

-- +goose Down
DROP INDEX telegram_delivery_receipt_created_at_idx;
