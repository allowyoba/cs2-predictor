-- +goose Up
CREATE TABLE chat_poll_media (
 chat_id bigint PRIMARY KEY REFERENCES telegram_chat(id) ON DELETE CASCADE ON UPDATE CASCADE,
 mode text NOT NULL DEFAULT 'NONE' CHECK(mode IN ('NONE','PHOTO','ANIMATION')),
 delivery text NOT NULL DEFAULT 'UPLOAD' CHECK(delivery IN ('UPLOAD','URL'))
);
INSERT INTO chat_poll_media(chat_id,mode,delivery)
 SELECT c.id,CASE WHEN COALESCE(p.enabled,false) THEN CASE WHEN COALESCE(a.enabled,false) THEN 'ANIMATION' ELSE 'PHOTO' END ELSE 'NONE' END,
 CASE WHEN COALESCE(u.enabled,false) THEN 'URL' ELSE 'UPLOAD' END
 FROM telegram_chat c
 LEFT JOIN notification_preference p ON p.scope='chat' AND p.subject_id=c.id AND p.kind='poll_media'
 LEFT JOIN notification_preference a ON a.scope='chat' AND a.subject_id=c.id AND a.kind='widget_motion'
 LEFT JOIN notification_preference u ON u.scope='chat' AND u.subject_id=c.id AND u.kind='poll_mp4';
DELETE FROM notification_preference WHERE scope='chat' AND kind IN ('poll_media','poll_mp4');
-- +goose Down
INSERT INTO notification_preference(scope,subject_id,kind,enabled)
 SELECT 'chat',chat_id,'poll_media',mode<>'NONE' FROM chat_poll_media
 UNION ALL SELECT 'chat',chat_id,'poll_mp4',delivery='URL' FROM chat_poll_media
 ON CONFLICT(scope,subject_id,kind) DO UPDATE SET enabled=excluded.enabled;
DROP TABLE chat_poll_media;
