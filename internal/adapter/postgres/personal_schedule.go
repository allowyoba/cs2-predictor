package postgres

import (
	"context"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

func (r *ScoringRepository) SubscriptionSchedule(ctx context.Context, chatID common.ChatID, game competition.GameCode, from time.Time, limit int, includePollLinks bool) ([]scoring.ScheduledPrediction, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH upcoming AS NOT MATERIALIZED (
			SELECT id, event_id FROM esport_match
			WHERE (status='NOT_STARTED' AND scheduled_at >= $3
			       OR status='POSTPONED' AND scheduled_at > $3)
			  AND scheduled_at < $3::timestamptz + interval '30 days'
		), followed_teams AS (
			SELECT team_id FROM target_subscription WHERE chat_id=$1 AND active AND team_id IS NOT NULL
			UNION
			SELECT tr.team_id FROM target_subscription ts
			JOIN team_roster tr ON tr.player_id=ts.player_id
			WHERE ts.chat_id=$1 AND ts.active
		), visible_matches AS (
			SELECT u.id FROM event_subscription es JOIN upcoming u ON u.event_id=es.event_id
			WHERE es.chat_id=$1 AND es.active
			UNION
			SELECT u.id FROM followed_teams ft JOIN match_team mt ON mt.team_id=ft.team_id
			JOIN upcoming u ON u.id=mt.match_id
		), scheduled AS (
			SELECT m.id, g.code, e.name, m.scheduled_at, m.status, m.version
			FROM visible_matches v JOIN esport_match m ON m.id=v.id
			JOIN tournament_event e ON e.id=m.event_id
			JOIN game g ON g.id=e.game_id
			JOIN telegram_chat c ON c.id=$1 AND c.active
			JOIN chat_enabled_game ceg ON ceg.chat_id=c.id AND ceg.game_id=e.game_id
			WHERE ($2::text='' OR g.code=$2)
			ORDER BY m.scheduled_at, m.id LIMIT $4
		)
		SELECT m.id, m.code, m.name, COALESCE(t1.name, ''), COALESCE(t2.name, ''),
		       m.scheduled_at, m.status, m.version, p.telegram_message_id, p.topic_id
		FROM scheduled m
		LEFT JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
		LEFT JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
		LEFT JOIN team t1 ON t1.id=mt1.team_id
		LEFT JOIN team t2 ON t2.id=mt2.team_id
		LEFT JOIN LATERAL (
		    SELECT telegram_message_id, topic_id FROM match_poll
		    WHERE $5 AND chat_id=$1 AND match_id=m.id AND status='OPEN'
		      AND telegram_message_id IS NOT NULL AND closes_at > $3
		    ORDER BY closes_at DESC, id LIMIT 1
		) p ON true
		ORDER BY m.scheduled_at, m.id`, chatID.Value, string(game), from, limit, includePollLinks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scoring.ScheduledPrediction
	for rows.Next() {
		var item scoring.ScheduledPrediction
		if err := rows.Scan(&item.MatchID.Value, &item.Game, &item.Event, &item.First, &item.Second, &item.StartsAt, &item.Status, &item.Version, &item.MessageID, &item.TopicID); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
