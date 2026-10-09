-- +goose Up
-- Keep notification opt-ins in one table. A missing row means off.
--
-- subject_id has no foreign key because it can identify a chat, user or configured
-- operator chat that hasn't been stored locally.
CREATE TABLE notification_preference (
    scope      text   NOT NULL CHECK (scope IN ('chat', 'user', 'operator')),
    subject_id bigint NOT NULL,
    kind       text   NOT NULL,
    enabled    boolean NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (scope, subject_id, kind)
);

-- The recipient lookups all ask "who, among these, has this kind on".
CREATE INDEX notification_preference_kind_idx
    ON notification_preference (scope, kind) WHERE enabled;

-- Carry across the three switches that already existed, so nobody who has
-- turned something on loses it. Everything else this release introduces
-- starts off, which is what it would have been anyway.
INSERT INTO notification_preference (scope, subject_id, kind, enabled)
SELECT 'user', id, 'recaps', true FROM telegram_user WHERE result_recaps;
INSERT INTO notification_preference (scope, subject_id, kind, enabled)
SELECT 'user', id, 'reminders', true FROM telegram_user WHERE poll_reminders;
INSERT INTO notification_preference (scope, subject_id, kind, enabled)
SELECT 'chat', id, 'streams', true FROM telegram_chat WHERE stream_announcements;

ALTER TABLE telegram_user DROP COLUMN result_recaps;
ALTER TABLE telegram_user DROP COLUMN poll_reminders;
ALTER TABLE telegram_chat DROP COLUMN stream_announcements;

-- +goose Down
ALTER TABLE telegram_user ADD COLUMN result_recaps boolean NOT NULL DEFAULT false;
ALTER TABLE telegram_user ADD COLUMN poll_reminders boolean NOT NULL DEFAULT false;
ALTER TABLE telegram_chat ADD COLUMN stream_announcements boolean NOT NULL DEFAULT false;

UPDATE telegram_user u SET result_recaps = true
  FROM notification_preference p
 WHERE p.scope = 'user' AND p.subject_id = u.id AND p.kind = 'recaps' AND p.enabled;
UPDATE telegram_user u SET poll_reminders = true
  FROM notification_preference p
 WHERE p.scope = 'user' AND p.subject_id = u.id AND p.kind = 'reminders' AND p.enabled;
UPDATE telegram_chat c SET stream_announcements = true
  FROM notification_preference p
 WHERE p.scope = 'chat' AND p.subject_id = c.id AND p.kind = 'streams' AND p.enabled;

DROP TABLE IF EXISTS notification_preference;
