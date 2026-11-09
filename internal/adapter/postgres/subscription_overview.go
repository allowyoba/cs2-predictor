package postgres

import (
	"context"
	"cs2predictor/internal/platform/common"
	"errors"
	"github.com/jackc/pgx/v5"
)

func (r *SubscriptionRepository) SubscriptionOverview(ctx context.Context, chat common.ChatID, event common.EventID) (common.SubscriptionOverview, error) {
	var out common.SubscriptionOverview
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT origin FROM event_subscription WHERE chat_id=$1 AND event_id=$2 AND active`, chat.Value, event.Value).Scan(&out.Origin)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT a.name,b.name,p.telegram_message_id,p.topic_id FROM esport_match m
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 JOIN team a ON a.id=t1.team_id JOIN team b ON b.id=t2.team_id
 LEFT JOIN match_poll p ON p.match_id=m.id AND p.chat_id=$1 AND p.status='OPEN'
 WHERE m.event_id=$2 AND m.status IN ('NOT_STARTED','RUNNING')
 ORDER BY m.scheduled_at NULLS LAST,m.id LIMIT 20`, chat.Value, event.Value)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var first, second string
		var message *int64
		var topic *int64
		if err := rows.Scan(&first, &second, &message, &topic); err != nil {
			return out, err
		}
		if out.NextMatch == "" {
			out.NextMatch = first + " — " + second
		}
		if message != nil {
			out.Polls = append(out.Polls, common.SubscriptionPoll{First: first, Second: second, MessageID: *message, TopicID: topic})
		}
	}
	return out, rows.Err()
}
