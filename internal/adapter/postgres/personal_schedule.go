package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// A postponed match can outlive the tournament's estimated end date.
const scheduleEvent = `e.status IN ('UPCOMING','RUNNING')`

// Both calendars follow the current roster, even before a poll is published.
const scheduleSubscriptions = `
 followed_teams AS (
    SELECT team_id FROM target_subscription WHERE chat_id=$1 AND active AND team_id IS NOT NULL
    UNION
    SELECT tr.team_id FROM target_subscription ts
    JOIN team_roster tr ON tr.player_id=ts.player_id WHERE ts.chat_id=$1 AND ts.active
 ), visible_matches AS (
    SELECT u.id FROM event_subscription es JOIN upcoming u ON u.event_id=es.event_id
    WHERE es.chat_id=$1 AND es.active
    UNION
    SELECT u.id FROM followed_teams ft JOIN match_team mt ON mt.team_id=ft.team_id
    JOIN upcoming u ON u.id=mt.match_id
 )`

// A subscription in another enabled game still means the group has finished setup.
func (r *CompetitionRepository) HasChatSubscriptions(ctx context.Context, id common.ChatID) (bool, error) {
	var followed bool
	err := executor(ctx, r.pool).QueryRow(ctx, `
        SELECT EXISTS (SELECT 1 FROM telegram_chat WHERE id=$1 AND active) AND (
          EXISTS (
            SELECT 1 FROM event_subscription es
            JOIN tournament_event e ON e.id=es.event_id
            JOIN chat_enabled_game g ON g.chat_id=es.chat_id AND g.game_id=e.game_id
            WHERE es.chat_id=$1 AND es.active AND `+subscribableEvent+`
          ) OR EXISTS (
            SELECT 1 FROM target_subscription ts
            LEFT JOIN team t ON t.id=ts.team_id
            LEFT JOIN player p ON p.id=ts.player_id
            JOIN chat_enabled_game g ON g.chat_id=ts.chat_id AND g.game_id=COALESCE(t.game_id,p.game_id)
            WHERE ts.chat_id=$1 AND ts.active
          )
        )`, id.Value).Scan(&followed)
	return followed, err
}

// The Telegram menu also shows matches in progress and their broadcast links.
func (r *CompetitionRepository) FindChatMatches(ctx context.Context, chatID common.ChatID, game competition.GameCode, now time.Time, limit int) ([]competition.Match, error) {
	if limit <= 0 {
		return nil, nil
	}
	return r.findMatches(ctx, `
        JOIN (
            WITH upcoming AS NOT MATERIALIZED (
                SELECT id, event_id FROM esport_match
                WHERE scheduled_at IS NOT NULL AND (
                    status='RUNNING' OR
                    (status='NOT_STARTED' AND (scheduled_at>=$3 OR actual_started_at<=$3)) OR
                    (status='POSTPONED' AND scheduled_at>$3 AND actual_started_at IS NULL)
                )
            ),`+scheduleSubscriptions+`
            SELECT id FROM visible_matches
        ) v ON v.id=m.id
        JOIN tournament_event e ON e.id=m.event_id
        JOIN game g ON g.id=e.game_id
        JOIN chat_enabled_game ceg ON ceg.game_id=g.id AND ceg.chat_id=$1
        JOIN telegram_chat c ON c.id=ceg.chat_id AND c.active
        WHERE ($2::text='' OR g.code=$2) AND `+scheduleEvent+`
          AND (mt1.team_id IS NOT NULL OR mt2.team_id IS NOT NULL)
        ORDER BY CASE WHEN m.actual_started_at<=$3 THEN m.actual_started_at ELSE m.scheduled_at END, m.id
        LIMIT $4`, chatID.Value, string(game), now, limit)
}

func (r *ScoringRepository) SubscriptionSchedule(ctx context.Context, chatID common.ChatID, game competition.GameCode, from time.Time, limit int, includePollLinks bool) ([]scoring.ScheduledPrediction, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH upcoming AS NOT MATERIALIZED (
			SELECT id, event_id FROM esport_match
			WHERE (status='NOT_STARTED' AND scheduled_at >= $3
			       OR status='POSTPONED' AND scheduled_at > $3)
			  AND (actual_started_at IS NULL OR actual_started_at > $3)
			  AND scheduled_at < $3::timestamptz + interval '30 days'
		),`+scheduleSubscriptions+`, favorite_matches AS (
   SELECT u.id FROM favorite_team f JOIN match_team mt ON mt.team_id=f.team_id
   JOIN upcoming u ON u.id=mt.match_id WHERE $1>0 AND f.user_id=$1
  ), scheduled AS (
			SELECT m.id, g.code, e.name, m.scheduled_at, m.status, m.version
			FROM (SELECT id FROM visible_matches UNION SELECT id FROM favorite_matches) v JOIN esport_match m ON m.id=v.id
			JOIN tournament_event e ON e.id=m.event_id
			JOIN game g ON g.id=e.game_id
			LEFT JOIN telegram_chat c ON c.id=$1 AND c.active
			LEFT JOIN chat_enabled_game ceg ON ceg.chat_id=c.id AND ceg.game_id=e.game_id
			WHERE ($2::text='' OR g.code=$2) AND `+scheduleEvent+`
			  AND (ceg.chat_id IS NOT NULL OR v.id IN (SELECT id FROM favorite_matches))
			ORDER BY m.scheduled_at, m.id LIMIT $4
		)
		SELECT m.id, m.code, m.name, `+pollTeamNames+`,
		       m.scheduled_at, m.status, m.version, p.telegram_message_id, p.topic_id
		FROM scheduled m
		LEFT JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
		LEFT JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
		LEFT JOIN team t1 ON t1.id=mt1.team_id
		LEFT JOIN team t2 ON t2.id=mt2.team_id
		LEFT JOIN LATERAL (
		    SELECT p.telegram_message_id, p.topic_id, p.first_team_id, p.second_team_id FROM match_poll p
		    WHERE $5 AND p.chat_id=$1 AND p.match_id=m.id AND p.status='OPEN'
		      AND p.closes_at=m.scheduled_at
		      AND p.telegram_message_id>0 AND p.closes_at>$3 AND `+matchingPollSides+`
		    ORDER BY p.closes_at DESC, p.id LIMIT 1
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

// Keep labels aligned with the published options when a provider swaps sides.
const pollTeamsReversed = `p.first_team_id=mt2.team_id AND p.second_team_id=mt1.team_id`
const pollTeamNames = `
 COALESCE(CASE WHEN ` + pollTeamsReversed + ` THEN t2.name ELSE t1.name END, '') AS first_name,
 COALESCE(CASE WHEN ` + pollTeamsReversed + ` THEN t1.name ELSE t2.name END, '') AS second_name`

const matchingPollSides = `((p.first_team_id IS NULL OR p.second_team_id IS NULL) OR
 (p.first_team_id=mt1.team_id AND p.second_team_id=mt2.team_id) OR
 (p.first_team_id=mt2.team_id AND p.second_team_id=mt1.team_id))`

const currentMatchJoins = `
 JOIN tournament_event e ON e.id=m.event_id AND e.status IN ('UPCOMING','RUNNING')
 JOIN chat_enabled_game g ON g.chat_id=c.id AND g.game_id=e.game_id
 JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
 JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
`

const currentMatchConditions = `
 AND m.status IN ('NOT_STARTED','POSTPONED') AND (m.actual_started_at IS NULL OR m.actual_started_at>$2)
 AND ` + matchingPollSides + `
 AND (NOT p.bot_managed_deadline OR p.closes_at=m.scheduled_at)
`

const currentPollJoins = `
 FROM match_poll p
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 JOIN esport_match m ON m.id=p.match_id
` + currentMatchJoins + `
 JOIN team t1 ON t1.id=mt1.team_id
 JOIN team t2 ON t2.id=mt2.team_id
 WHERE p.status='OPEN' AND p.closes_at>$2 AND p.telegram_poll_id IS NOT NULL` + currentMatchConditions

const openPollJoins = currentPollJoins + ` AND p.telegram_message_id>0`

func (r *ScoringRepository) PendingPolls(ctx context.Context, user common.UserID, now time.Time, limit int) ([]scoring.PendingPoll, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
 SELECT chat_id,title,first_name,second_name,closes_at,telegram_message_id,topic_id FROM (
 SELECT DISTINCT ON (p.chat_id) c.id AS chat_id,c.title,`+pollTeamNames+`,p.closes_at,p.telegram_message_id,p.topic_id,p.id
`+unansweredGroupPolls+`
 ORDER BY p.chat_id,p.closes_at,p.id
 ) candidates ORDER BY closes_at,id LIMIT $3`, user.Value, now, min(limit, 10))
	if err != nil {
		return nil, err
	}
	return scanPendingPolls(rows)
}

func (r *ScoringRepository) TopicPolls(ctx context.Context, chatID common.ChatID, now time.Time, topic int64) ([]scoring.PendingPoll, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT c.id,c.title,`+pollTeamNames+`,p.closes_at,p.telegram_message_id,p.topic_id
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

// RecentChatResults excludes other groups' polls and pending corrections.
func (r *CompetitionRepository) RecentChatResults(ctx context.Context, id common.ChatID) ([]competition.Match, error) {
	return r.findMatches(ctx, `
 WHERE m.status='FINISHED' AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL
 AND EXISTS (SELECT 1 FROM match_poll p JOIN match_settlement s ON s.poll_id=p.id
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 WHERE p.match_id=m.id AND p.chat_id=$1 AND p.status='CLOSED' AND NOT s.needs_vote_recount
 AND ((p.first_team_id=mt1.team_id AND p.second_team_id=mt2.team_id)
 OR (p.first_team_id=mt2.team_id AND p.second_team_id=mt1.team_id)))
 ORDER BY COALESCE(m.actual_started_at,m.scheduled_at) DESC NULLS LAST,m.id LIMIT 5`, id.Value)
}
