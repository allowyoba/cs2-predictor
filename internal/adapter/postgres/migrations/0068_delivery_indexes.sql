-- +goose Up
CREATE INDEX match_poll_match_idx ON match_poll(match_id);
DROP INDEX idx_outbox_pending;
DROP INDEX idx_outbox_published_at;
CREATE INDEX idx_outbox_pending ON outbox_event(next_attempt_at,occurred_at)
 WHERE published_at IS NULL AND discarded_at IS NULL;
CREATE INDEX idx_outbox_completed_at ON outbox_event((COALESCE(published_at,discarded_at)))
 WHERE COALESCE(published_at,discarded_at) IS NOT NULL;
CREATE INDEX donation_invoice_unpaid_idx ON donation_invoice(created_at) WHERE paid_at IS NULL;
ALTER TABLE donation_invoice ADD CONSTRAINT donation_invoice_receipt_complete CHECK ((telegram_charge_id IS NULL)=(paid_at IS NULL));

-- +goose Down
ALTER TABLE donation_invoice DROP CONSTRAINT donation_invoice_receipt_complete;
DROP INDEX donation_invoice_unpaid_idx;
DROP INDEX idx_outbox_completed_at;
CREATE INDEX idx_outbox_published_at ON outbox_event(published_at) WHERE published_at IS NOT NULL;
DROP INDEX idx_outbox_pending;
CREATE INDEX idx_outbox_pending ON outbox_event(next_attempt_at,occurred_at) WHERE published_at IS NULL;
DROP INDEX match_poll_match_idx;
