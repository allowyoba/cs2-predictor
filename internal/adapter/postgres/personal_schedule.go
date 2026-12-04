package postgres

import (
	"context"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

func (r *ScoringRepository) SubscriptionSchedule(ctx context.Context, chatID common.ChatID, game competition.GameCode, from time.Time) ([]scoring.ScheduledPrediction, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT m.id, g.code, e.name, COALESCE(t1.name, ''), COALESCE(t2.name, ''),
		       m.scheduled_at, m.version, p.telegram_message_id, p.topic_id
		FROM esport_match m
		JOIN tournament_event e ON e.id=m.event_id
		JOIN game g ON g.id=e.game_id
		JOIN telegram_chat c ON c.id=$1 AND c.active
		JOIN chat_enabled_game ceg ON ceg.chat_id=c.id AND ceg.game_id=e.game_id
		LEFT JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
		LEFT JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
		LEFT JOIN team t1 ON t1.id=mt1.team_id
		LEFT JOIN team t2 ON t2.id=mt2.team_id
		LEFT JOIN LATERAL (
		    SELECT telegram_message_id, topic_id FROM match_poll
		    WHERE chat_id=c.id AND match_id=m.id AND status='OPEN'
		      AND telegram_message_id IS NOT NULL AND closes_at > $3
		    ORDER BY closes_at DESC, id LIMIT 1
		) p ON true
		WHERE m.status='NOT_STARTED' AND m.scheduled_at >= $3
		  AND m.scheduled_at < $3::timestamptz + interval '30 days'
		  AND ($2::text='' OR g.code=$2)
		  AND (
		    EXISTS (SELECT 1 FROM event_subscription es
		            WHERE es.chat_id=c.id AND es.event_id=e.id AND es.active)
		    OR EXISTS (SELECT 1 FROM target_subscription ts
		               WHERE ts.chat_id=c.id AND ts.active
		               AND (ts.team_id IN (mt1.team_id, mt2.team_id) OR EXISTS (
		                 SELECT 1 FROM target_follow_match fm
		                 WHERE fm.subscription_id=ts.id AND fm.match_id=m.id)))
		  )
		ORDER BY m.scheduled_at, m.id LIMIT 100`, chatID.Value, string(game), from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scoring.ScheduledPrediction
	for rows.Next() {
		var item scoring.ScheduledPrediction
		if err := rows.Scan(&item.MatchID.Value, &item.Game, &item.Event, &item.First, &item.Second, &item.StartsAt, &item.Version, &item.MessageID, &item.TopicID); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
