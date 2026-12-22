-- +goose Up
ALTER TABLE chat_poll_media ALTER COLUMN mode SET DEFAULT 'PHOTO';

-- Migration 84 populated NONE even for untouched chats. Leave later writes,
-- audited opt-outs and restores with ambiguous transaction IDs alone.
UPDATE chat_poll_media m SET mode = 'PHOTO'
WHERE m.mode = 'NONE' AND m.delivery = 'UPLOAD'
  AND EXISTS (SELECT 1 FROM goose_db_version v
              WHERE v.version_id = 84 AND v.is_applied AND v.xmin = m.xmin)
  AND NOT EXISTS (SELECT 1 FROM goose_db_version v WHERE v.version_id <> 84 AND v.xmin = m.xmin)
  AND NOT EXISTS (SELECT 1 FROM admin_action_log l WHERE l.chat_id = m.chat_id
                  AND (l.kind ILIKE '%media%' OR l.detail ILIKE '%poll_media%'));

-- +goose Down
UPDATE chat_poll_media m SET mode = 'NONE'
WHERE m.mode = 'PHOTO'
  AND EXISTS (SELECT 1 FROM goose_db_version v
              WHERE v.version_id = 130 AND v.is_applied AND v.xmin = m.xmin)
  AND NOT EXISTS (SELECT 1 FROM goose_db_version v WHERE v.version_id <> 130 AND v.xmin = m.xmin);
ALTER TABLE chat_poll_media ALTER COLUMN mode SET DEFAULT 'NONE';
