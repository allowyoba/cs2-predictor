-- +goose Up
ALTER TABLE telegram_published_post
 ADD COLUMN schedule_digest text NOT NULL DEFAULT '',
 ADD COLUMN schedule_due_at timestamptz;
CREATE INDEX telegram_schedule_due ON telegram_published_post(schedule_due_at)
 WHERE schedule_due_at IS NOT NULL;

-- +goose Down
DROP INDEX telegram_schedule_due;
ALTER TABLE telegram_published_post DROP COLUMN schedule_due_at, DROP COLUMN schedule_digest;
