package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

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
		), favorite_matches AS (
   SELECT u.id FROM favorite_team f JOIN match_team mt ON mt.team_id=f.team_id
   JOIN upcoming u ON u.id=mt.match_id WHERE $1>0 AND f.user_id=$1
  ), scheduled AS (
			SELECT m.id, g.code, e.name, m.scheduled_at, m.status, m.version
			FROM (SELECT id FROM visible_matches UNION SELECT id FROM favorite_matches) v JOIN esport_match m ON m.id=v.id
			JOIN tournament_event e ON e.id=m.event_id
			JOIN game g ON g.id=e.game_id
			LEFT JOIN telegram_chat c ON c.id=$1 AND c.active
			LEFT JOIN chat_enabled_game ceg ON ceg.chat_id=c.id AND ceg.game_id=e.game_id
			WHERE ($2::text='' OR g.code=$2) AND (ceg.chat_id IS NOT NULL OR v.id IN (SELECT id FROM favorite_matches))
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

const visiblePollSubscription = ` AND (EXISTS(SELECT 1 FROM event_subscription es WHERE es.chat_id=p.chat_id AND es.event_id=m.event_id AND es.active)
 OR EXISTS(SELECT 1 FROM target_follow_match fm JOIN target_subscription ts ON ts.id=fm.subscription_id
 WHERE fm.match_id=m.id AND ts.chat_id=p.chat_id AND ` + currentRecordedFollow + `))`

const matchingPollSides = `((p.first_team_id IS NULL OR p.second_team_id IS NULL) OR
 (p.first_team_id=mt1.team_id AND p.second_team_id=mt2.team_id) OR
 (p.first_team_id=mt2.team_id AND p.second_team_id=mt1.team_id))`

const openPollJoins = `
 FROM match_poll p
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 JOIN esport_match m ON m.id=p.match_id
 JOIN tournament_event e ON e.id=m.event_id AND e.status IN ('UPCOMING','RUNNING')
 JOIN chat_enabled_game g ON g.chat_id=c.id AND g.game_id=e.game_id
 JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
 JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
 JOIN team t1 ON t1.id=mt1.team_id
 JOIN team t2 ON t2.id=mt2.team_id
 WHERE p.status='OPEN' AND p.closes_at>$2 AND p.telegram_message_id>0 AND p.telegram_poll_id IS NOT NULL
 AND m.status IN ('NOT_STARTED','POSTPONED') AND (m.actual_started_at IS NULL OR m.actual_started_at>$2)
 AND ` + matchingPollSides + `
 AND (NOT p.bot_managed_deadline OR p.closes_at=m.scheduled_at)
`

func (r *ScoringRepository) PendingPolls(ctx context.Context, user common.UserID, now time.Time, limit int) ([]scoring.PendingPoll, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
 SELECT chat_id,title,first_name,second_name,closes_at,telegram_message_id,topic_id FROM (
 SELECT DISTINCT ON (p.chat_id) c.id AS chat_id,c.title,t1.name AS first_name,t2.name AS second_name,p.closes_at,p.telegram_message_id,p.topic_id,p.id
`+openPollJoins+`
 AND EXISTS (SELECT 1 FROM prediction_vote v JOIN match_poll prev ON prev.id=v.poll_id WHERE v.user_id=$1 AND prev.chat_id=c.id)
 AND NOT EXISTS (SELECT 1 FROM prediction_vote v WHERE v.poll_id=p.id AND v.user_id=$1)
 AND NOT EXISTS (SELECT 1 FROM early_telegram_vote v WHERE v.telegram_poll_id=p.telegram_poll_id AND v.user_id=$1)
 ORDER BY p.chat_id,p.closes_at,p.id
 ) candidates ORDER BY closes_at,id LIMIT $3`, user.Value, now, min(limit, 10))
	if err != nil {
		return nil, err
	}
	return scanPendingPolls(rows)
}

func (r *ScoringRepository) TopicPolls(ctx context.Context, chatID common.ChatID, now time.Time, topic int64) ([]scoring.PendingPoll, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT c.id,c.title,t1.name,t2.name,p.closes_at,p.telegram_message_id,p.topic_id
 `+openPollJoins+`
 AND p.chat_id=$1 AND COALESCE(p.topic_id,0)=$3 AND m.scheduled_at=p.closes_at
`+visiblePollSubscription+`
 ORDER BY p.closes_at,p.id LIMIT 7`, chatID.Value, now, topic)
	if err != nil {
		return nil, err
	}
	return scanPendingPolls(rows)
}

func scanPendingPolls(rows pgx.Rows) ([]scoring.PendingPoll, error) {
	defer rows.Close()
	var result []scoring.PendingPoll
	for rows.Next() {
		var x scoring.PendingPoll
		if err := rows.Scan(&x.ChatID.Value, &x.ChatTitle, &x.First, &x.Second, &x.ClosesAt, &x.MessageID, &x.TopicID); err != nil {
			return nil, err
		}
		result = append(result, x)
	}
	return result, rows.Err()
}
