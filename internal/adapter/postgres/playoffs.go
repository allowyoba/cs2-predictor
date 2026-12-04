package postgres

import (
	"context"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

func (r *ScoringRepository) PersonalPlayoffs(ctx context.Context, userID common.UserID, game competition.GameCode, chatID *common.ChatID) ([]scoring.PlayoffMatch, error) {
	var chatFilter *int64
	if chatID != nil {
		chatFilter = &chatID.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH voted_events AS (
		    SELECT DISTINCT m.event_id
		    FROM prediction_vote v
		    JOIN match_poll p ON p.id=v.poll_id AND p.status<>'CANCELLED'
		    JOIN esport_match m ON m.id=p.match_id
		    WHERE v.user_id=$1 AND ($3::bigint IS NULL OR p.chat_id=$3)
		), rounds AS (
		    SELECT m.id, m.event_id, es.name, m.scheduled_at,
		           CASE
		             WHEN stage.key LIKE '%quarterfinal%' THEN 1
		             WHEN stage.key LIKE '%semifinal%' THEN 2
		             WHEN stage.key IN ('final','finals','grandfinal','grandfinals') THEN 3
		           END AS stage_order
		    FROM voted_events v
		    JOIN esport_match m ON m.event_id=v.event_id AND m.status NOT IN ('CANCELLED','FORFEIT')
		    JOIN event_stage es ON es.id=m.stage_id AND es.event_id=m.event_id
		    CROSS JOIN LATERAL (SELECT `+majorStageName+` AS key) stage
		    JOIN tournament_event e ON e.id=m.event_id
		    JOIN game g ON g.id=e.game_id
		    WHERE ($2::text='' OR g.code=$2)
		), selected AS (
		    SELECT x.event_id
		    FROM rounds x
		    WHERE x.stage_order IS NOT NULL
		    GROUP BY x.event_id
		    HAVING count(DISTINCT x.stage_order) >= 2
		    ORDER BY max(x.scheduled_at) DESC NULLS LAST, x.event_id LIMIT 1
		)
		SELECT e.name, x.name, COALESCE(t1.name,''), COALESCE(t2.name,''), x.scheduled_at,
		       pick.first_score, pick.second_score, m.first_score, m.second_score, pick.points
		FROM selected y JOIN rounds x ON x.event_id=y.event_id AND x.stage_order IS NOT NULL
		JOIN esport_match m ON m.id=x.id
		JOIN tournament_event e ON e.id=x.event_id
		LEFT JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
		LEFT JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
		LEFT JOIN team t1 ON t1.id=mt1.team_id
		LEFT JOIN team t2 ON t2.id=mt2.team_id
		LEFT JOIN LATERAL (
		   SELECT CASE WHEN p.first_team_id=mt2.team_id AND p.second_team_id=mt1.team_id THEN o.second_score ELSE o.first_score END AS first_score,
		          CASE WHEN p.first_team_id=mt2.team_id AND p.second_team_id=mt1.team_id THEN o.first_score ELSE o.second_score END AS second_score,
		          CASE WHEN ms.poll_id IS NOT NULL THEN COALESCE(a.points,0) END AS points
		   FROM match_poll p JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id=$1
		   JOIN poll_option o ON o.poll_id=p.id AND o.option_index=v.option_index
		   LEFT JOIN match_settlement ms ON ms.poll_id=p.id
		   LEFT JOIN score_award a ON a.poll_id=p.id AND a.user_id=v.user_id
		   WHERE p.match_id=m.id AND p.status<>'CANCELLED' AND ($3::bigint IS NULL OR p.chat_id=$3)
		   ORDER BY v.voted_at DESC, p.id LIMIT 1
		) pick ON true
		ORDER BY x.stage_order, x.name, x.scheduled_at, x.id LIMIT 64`, userID.Value, string(game), chatFilter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scoring.PlayoffMatch
	for rows.Next() {
		var m scoring.PlayoffMatch
		var pf, ps, af, as *int
		if err := rows.Scan(&m.Event, &m.Stage, &m.First, &m.Second, &m.StartsAt, &pf, &ps, &af, &as, &m.Points); err != nil {
			return nil, err
		}
		if pf != nil && ps != nil {
			m.Predicted = &competition.MatchScore{First: *pf, Second: *ps}
		}
		if af != nil && as != nil {
			m.Actual = &competition.MatchScore{First: *af, Second: *as}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
