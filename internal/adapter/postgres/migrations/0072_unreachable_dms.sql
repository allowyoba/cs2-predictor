-- +goose Up
ALTER TABLE telegram_user ADD COLUMN dm_unavailable_since timestamptz;
-- Retire existing failed private deliveries with a confirmed permanent refusal.
UPDATE telegram_user u SET dm_reachable=false,dm_unavailable_since=now()
 WHERE EXISTS(SELECT 1 FROM outbox_event o WHERE o.payload->>'chatId'=u.id::text
 AND o.event_type LIKE 'telegram.%' AND o.published_at IS NULL
 AND (NOT u.dm_reachable OR u.updated_at<=o.occurred_at)
 AND (o.last_error ILIKE '%bot was blocked%' OR o.last_error ILIKE '%user is deactivated%'
 OR o.last_error ILIKE '%bot can''t initiate conversation%'));
UPDATE outbox_event o SET discarded_at=now()
 FROM telegram_user u WHERE u.dm_unavailable_since IS NOT NULL AND o.payload->>'chatId'=u.id::text
 AND o.event_type LIKE 'telegram.%' AND o.published_at IS NULL AND o.discarded_at IS NULL;

-- +goose Down
ALTER TABLE telegram_user DROP COLUMN dm_unavailable_since;
