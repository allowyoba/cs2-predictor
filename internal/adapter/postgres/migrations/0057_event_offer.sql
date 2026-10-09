-- +goose Up
-- Record each chat/event offer decision so a scheduled sweep can retry discovery missed
-- due to late tiers or chat settings.
--
-- The unique pair prevents repeated checks from producing duplicate offers or
-- auto-subscriptions.
CREATE TABLE event_offer (
    chat_id    bigint      NOT NULL,
    event_id   uuid        NOT NULL REFERENCES tournament_event (id) ON DELETE CASCADE,
    kind       text        NOT NULL CHECK (kind IN ('OFFERED', 'AUTO_SUBSCRIBED')),
    decided_at timestamptz NOT NULL,
    PRIMARY KEY (chat_id, event_id)
);

-- A tournament a chat is already subscribed to is settled business: it must
-- not be offered retroactively just because this table is new. Everything
-- else stays absent on purpose, so the tournaments that were missed while
-- the offer was one-shot do still reach their chats — a few per run, see
-- app.EventOfferReconciler's per-run cap.
INSERT INTO event_offer (chat_id, event_id, kind, decided_at)
SELECT chat_id, event_id, 'AUTO_SUBSCRIBED', subscribed_at
  FROM event_subscription
ON CONFLICT DO NOTHING;

-- +goose Down
DROP TABLE IF EXISTS event_offer;
