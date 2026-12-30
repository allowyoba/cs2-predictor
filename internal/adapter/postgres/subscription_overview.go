package postgres

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"github.com/jackc/pgx/v5"
)

func (r *SubscriptionRepository) SubscriptionOverview(ctx context.Context, chat common.ChatID, event common.EventID) (common.SubscriptionOverview, error) {
	var out common.SubscriptionOverview
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT origin FROM event_subscription WHERE chat_id=$1 AND event_id=$2 AND active`, chat.Value, event.Value).Scan(&out.Origin)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT `+pollTeamNames+`,p.telegram_message_id,p.topic_id
 FROM esport_match m JOIN tournament_event e ON e.id=m.event_id
 JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
 JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
 JOIN team t1 ON t1.id=mt1.team_id JOIN team t2 ON t2.id=mt2.team_id
 LEFT JOIN match_poll p ON p.match_id=m.id AND p.chat_id=$1 AND p.status='OPEN'
   AND p.telegram_message_id>0 AND p.closes_at=m.scheduled_at AND p.closes_at>now()
   AND m.status IN ('NOT_STARTED','POSTPONED') AND (m.actual_started_at IS NULL OR m.actual_started_at>now())
   AND e.status IN ('UPCOMING','RUNNING') AND `+matchingPollSides+`
   AND EXISTS(SELECT 1 FROM event_subscription es JOIN telegram_chat c ON c.id=es.chat_id AND c.active
     JOIN chat_enabled_game g ON g.chat_id=c.id AND g.game_id=e.game_id
     WHERE es.chat_id=$1 AND es.event_id=m.event_id AND es.active)
 WHERE m.event_id=$2 AND (m.status IN ('NOT_STARTED','RUNNING') OR (m.status='POSTPONED' AND m.scheduled_at>now()))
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
