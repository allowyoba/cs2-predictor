-- +goose Up
ALTER TABLE telegram_delivery_receipt
 ADD COLUMN result_poll_id uuid REFERENCES match_poll(id) ON DELETE SET NULL,
 ADD COLUMN result_queued_at timestamptz;
CREATE INDEX receipt_result_history ON telegram_delivery_receipt(result_poll_id,result_queued_at)
 WHERE result_poll_id IS NOT NULL;

-- +goose Down
ALTER TABLE telegram_delivery_receipt DROP COLUMN result_poll_id, DROP COLUMN result_queued_at;
