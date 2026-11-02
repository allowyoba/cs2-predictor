-- +goose Up
ALTER TABLE telegram_chat ADD COLUMN publish_matches_immediately boolean NOT NULL DEFAULT false;

-- Preserve delivery state and pending notices created before eventId was in the payload.
UPDATE outbox_event SET payload = payload || jsonb_build_object('eventId', aggregate_id)
WHERE event_type = 'telegram.event-eve' AND NOT payload ? 'eventId';

INSERT INTO scheduled_report(chat_id, report_type, period_key, created_at)
SELECT r.chat_id, 'EVENT_EVE_DELIVERED', r.period_key, r.created_at
FROM scheduled_report r
WHERE r.report_type = 'EVENT_EVE'
AND NOT EXISTS (
    SELECT 1 FROM outbox_event o
    WHERE o.event_type = 'telegram.event-eve' AND o.aggregate_id = r.period_key
      AND (o.payload->>'chatId')::bigint = r.chat_id
      AND o.published_at IS NULL AND o.discarded_at IS NULL
)
ON CONFLICT DO NOTHING;

-- +goose Down
ALTER TABLE telegram_chat DROP COLUMN publish_matches_immediately;
