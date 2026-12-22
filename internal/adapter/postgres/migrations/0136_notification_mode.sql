-- +goose Up
ALTER TABLE telegram_chat ADD COLUMN notification_mode smallint NOT NULL DEFAULT 0
    CHECK (notification_mode BETWEEN 0 AND 3);
ALTER TABLE telegram_published_post
 ADD COLUMN result_bucket text NOT NULL DEFAULT '',
 ADD COLUMN result_line jsonb,
 ADD CONSTRAINT result_line_scoped CHECK ((result_bucket='')=(result_line IS NULL));
CREATE INDEX published_result_group ON telegram_published_post(chat_id,topic_id,result_bucket,message_id DESC)
 WHERE result_bucket<>'';

-- +goose Down
DROP INDEX published_result_group;
ALTER TABLE telegram_published_post DROP CONSTRAINT result_line_scoped, DROP COLUMN result_bucket, DROP COLUMN result_line;
ALTER TABLE telegram_chat DROP COLUMN notification_mode;
