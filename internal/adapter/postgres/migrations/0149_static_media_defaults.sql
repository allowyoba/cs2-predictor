-- +goose Up
UPDATE chat_poll_media SET mode='PHOTO' WHERE mode='ANIMATION';
UPDATE notification_preference SET enabled=false WHERE scope='chat' AND kind='widget_motion' AND enabled;

-- +goose Down
-- Explicit choices made after this migration must not be overwritten on rollback.
SELECT 1;
