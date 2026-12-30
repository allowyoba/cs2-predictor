package postgres

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

func (r *ScoringRepository) AIStates(ctx context.Context, user common.UserID, ids []common.PollID) (map[common.PollID]common.AIState, error) {
	values := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT p.id,CASE
 WHEN NOT `+aiOptedIn+` THEN 'DISABLED'
 WHEN p.status='CANCELLED' OR m.status IN ('CANCELLED','FORFEIT') THEN 'UNAVAILABLE'
 WHEN f.match_id IS NOT NULL AND (m.series_kind<>f.series_kind OR m.series_size<>f.series_size
 OR NOT COALESCE(f.predicted_at<COALESCE(m.actual_started_at,m.scheduled_at) AND f.predicted_at<p.closes_at,false)
 OR (x.poll_id IS NOT NULL AND NOT (`+aiTimelyForecast+`))
 OR NOT EXISTS(SELECT 1 FROM match_team t1 JOIN match_team t2 ON t2.match_id=t1.match_id AND t2.position=2
 WHERE t1.match_id=m.id AND t1.position=1 AND `+aiTeamOrder+`<>0 AND `+aiPollOrder+`<>0)) THEN 'STALE'
 WHEN f.match_id IS NOT NULL AND x.poll_id IS NOT NULL THEN 'SAVED'
 WHEN NOT COALESCE(`+aiPollReady+`,false) OR m.status<>'NOT_STARTED' OR p.closes_at<=now()
 OR m.actual_started_at<=now() OR m.scheduled_at<=now() THEN 'UNAVAILABLE'
 WHEN f.match_id IS NOT NULL THEN 'PENDING'
 WHEN a.status='SAVED' THEN 'UNAVAILABLE'
 WHEN a.status='REQUESTED' AND a.attempted_at<now()-interval '2 minutes' THEN 'INTERRUPTED'
 WHEN a.status='REQUESTED' THEN 'REQUESTED'
 WHEN a.status IS NOT NULL AND NOT COALESCE(`+aiRetryEligible+`,false) THEN a.status
 WHEN m.scheduled_at IS NULL OR NOT EXISTS(SELECT 1 FROM match_team t WHERE t.match_id=m.id HAVING count(*)=2) THEN 'INSUFFICIENT'
 WHEN m.scheduled_at>now()+interval '15 minutes' THEN 'WAITING'
 WHEN m.scheduled_at<=now()+interval '1 minute' THEN 'UNAVAILABLE'
 WHEN a.status IS NOT NULL AND (a.finished_at IS NULL OR a.finished_at+interval '1 minute'>=least(p.closes_at,m.scheduled_at-interval '1 minute',m.actual_started_at)) THEN 'UNAVAILABLE'
 WHEN EXISTS(SELECT 1 FROM provider_request_budget WHERE provider='openrouter-ai' AND day=(now() AT TIME ZONE 'UTC')::date AND attempts>=50) OR (SELECT COALESCE(sum(attempts),0) FROM provider_request_budget WHERE provider='openrouter-ai' AND day>=date_trunc('month',now() AT TIME ZONE 'UTC')::date AND day<(date_trunc('month',now() AT TIME ZONE 'UTC')+interval '1 month')::date)>=900 THEN 'QUOTA'
 WHEN cooldown.retry_after>=least(p.closes_at,m.scheduled_at-interval '1 minute',m.actual_started_at) THEN 'UNAVAILABLE'
 WHEN cooldown.retry_after>now() THEN 'PAUSED'
 WHEN a.status IS NOT NULL THEN 'RETRY'
 ELSE 'PENDING' END
 FROM match_poll p JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id=$1
 JOIN esport_match m ON m.id=p.match_id
 LEFT JOIN provider_retry_state cooldown ON cooldown.provider='openrouter-ai'
 LEFT JOIN ai_poll_entry x ON x.poll_id=p.id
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
