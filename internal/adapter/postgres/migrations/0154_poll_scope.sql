-- +goose Up
ALTER TABLE event_subscription
 ADD COLUMN poll_match_ids uuid[],
 ADD COLUMN poll_until timestamptz,
 ADD CONSTRAINT event_subscription_scope CHECK (
   (poll_match_ids IS NULL AND poll_until IS NULL)
   OR (poll_match_ids IS NOT NULL AND cardinality(poll_match_ids)>0 AND poll_until IS NOT NULL)
 );

-- +goose Down
ALTER TABLE event_subscription DROP COLUMN poll_match_ids, DROP COLUMN poll_until;
