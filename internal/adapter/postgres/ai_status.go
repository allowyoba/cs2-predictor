package postgres

import (
	"context"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
)

func (r *ScoringRepository) AIStates(ctx context.Context, user common.UserID, ids []common.PollID) (map[common.PollID]common.AIState, error) {
	values := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT p.id,CASE
 WHEN NOT `+aiOptedIn+` THEN 'DISABLED'
 WHEN f.match_id IS NOT NULL AND (m.series_kind<>f.series_kind OR m.series_size<>f.series_size
 OR NOT COALESCE(f.predicted_at<COALESCE(m.actual_started_at,m.scheduled_at) AND f.predicted_at<p.closes_at,false)
 OR EXISTS(SELECT 1 FROM ai_poll_entry x WHERE x.poll_id=p.id AND NOT (`+aiTimelyForecast+`))
 OR NOT EXISTS(SELECT 1 FROM match_team t1 JOIN match_team t2 ON t2.match_id=t1.match_id AND t2.position=2
 WHERE t1.match_id=m.id AND t1.position=1 AND ((t1.team_id=f.first_team_id AND t2.team_id=f.second_team_id) OR (t1.team_id=f.second_team_id AND t2.team_id=f.first_team_id)))) THEN 'STALE'
 WHEN f.match_id IS NOT NULL THEN 'SAVED'
 WHEN a.status='REQUESTED' AND a.attempted_at<now()-interval '2 minutes' THEN 'INTERRUPTED'
 WHEN a.status IS NOT NULL THEN a.status
 WHEN m.scheduled_at IS NULL OR NOT EXISTS(SELECT 1 FROM match_team t WHERE t.match_id=m.id HAVING count(*)=2) THEN 'INSUFFICIENT'
 WHEN m.scheduled_at>now()+interval '15 minutes' THEN 'WAITING'
 WHEN m.status<>'NOT_STARTED' OR p.status<>'OPEN' OR p.closes_at<=now() OR m.scheduled_at<=now()+interval '1 minute' THEN 'UNAVAILABLE'
 WHEN EXISTS(SELECT 1 FROM provider_request_budget WHERE provider='openrouter-ai' AND day=(now() AT TIME ZONE 'UTC')::date AND attempts>=60) OR (SELECT COALESCE(sum(attempts),0) FROM provider_request_budget WHERE provider='openrouter-ai' AND day>=date_trunc('month',now() AT TIME ZONE 'UTC')::date AND day<(date_trunc('month',now() AT TIME ZONE 'UTC')+interval '1 month')::date)>=900 THEN 'QUOTA'
 ELSE 'PENDING' END
 FROM match_poll p JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id=$1
 JOIN esport_match m ON m.id=p.match_id
 LEFT JOIN ai_prediction_attempt a ON a.match_id=m.id LEFT JOIN ai_prediction f ON f.match_id=m.id
 WHERE p.id=ANY($2)`, user.Value, values)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[common.PollID]common.AIState{}
	for rows.Next() {
		var id common.PollID
		var state common.AIState
		if err := rows.Scan(&id.Value, &state.Status); err != nil {
			return nil, err
		}
		out[id] = state
	}
	return out, rows.Err()
}
