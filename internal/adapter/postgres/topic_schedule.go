package postgres

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

func (r *TelegramMedia) TopicSchedule(ctx context.Context, chatID, topic int64) (common.TopicSchedule, error) {
	var b common.TopicSchedule
	b.ChatID, b.TopicID, b.Key = chatID, topic, "topic-schedule"
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT message_id,media,schedule_digest,schedule_due_at
 FROM telegram_published_post WHERE chat_id=$1 AND topic_id=$2 AND post_key='topic-schedule'`, chatID, topic).Scan(&b.MessageID, &b.Media, &b.Digest, &b.LeaseUntil)
	b.Enabled = b.LeaseUntil != nil
	if errors.Is(err, pgx.ErrNoRows) {
		return b, nil
	}
	return b, err
}

func (r *TelegramMedia) SaveTopicSchedule(ctx context.Context, b common.TopicSchedule, now time.Time) error {
	var due *time.Time
	if b.Enabled {
		next := now.Add(time.Minute)
		due = &next
	}
	if b.LeaseUntil != nil {
		// A delayed refresh cannot recreate a deleted board or supersede a newer lease.
		_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE telegram_published_post
 SET media=$4,schedule_digest=$5,schedule_due_at=$6,updated_at=now()
 WHERE chat_id=$1 AND topic_id=$2 AND post_key='topic-schedule'
 AND message_id=$3 AND schedule_due_at=$7 AND schedule_due_at>$8 AND schedule_due_at>statement_timestamp()`,
			b.ChatID, b.TopicID, b.MessageID, b.Media, b.Digest, due, b.LeaseUntil, now)
		return err
	}
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO telegram_published_post
 (chat_id,topic_id,post_key,message_id,media,schedule_digest,schedule_due_at)
 VALUES($1,$2,'topic-schedule',$3,$4,$5,$6)
 ON CONFLICT(chat_id,topic_id,post_key) DO UPDATE SET message_id=excluded.message_id,
 media=excluded.media,schedule_digest=excluded.schedule_digest,schedule_due_at=excluded.schedule_due_at,updated_at=now()`,
		b.ChatID, b.TopicID, b.MessageID, b.Media, b.Digest, due)
	return err
}

// Lease before dispatch so an unavailable topic does not monopolize the queue.
func (r *TelegramMedia) DueTopicSchedules(ctx context.Context, now time.Time) ([]common.TopicSchedule, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `WITH work AS (
 SELECT p.chat_id,p.topic_id FROM telegram_published_post p JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 WHERE p.post_key='topic-schedule' AND p.schedule_due_at<=$1 ORDER BY p.schedule_due_at LIMIT 32
 FOR UPDATE OF p SKIP LOCKED
 )
 UPDATE telegram_published_post p SET schedule_due_at=$1::timestamptz+interval '1 minute'
 FROM work w WHERE p.chat_id=w.chat_id AND p.topic_id=w.topic_id AND p.post_key='topic-schedule'
 RETURNING p.chat_id,p.topic_id,p.message_id,p.schedule_due_at`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (common.TopicSchedule, error) {
		var s common.TopicSchedule
		err := row.Scan(&s.ChatID, &s.TopicID, &s.MessageID, &s.LeaseUntil)
		return s, err
	})
}
