package postgres

import (
	"context"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// Standard activity includes every native prediction; odds-only activity requires a valid settled snapshot.
const oddsActivity = pricedVotes + ` AND p.chat_id=$1
 ), activity AS (
 SELECT poll_id FROM priced
 UNION SELECT v.poll_id FROM prediction_vote v JOIN match_poll p ON p.id=v.poll_id
 WHERE $2::boolean AND p.chat_id=$1 AND p.status<>'CANCELLED'
 ) `

func (r *OddsRepository) AvailableOddsMonths(ctx context.Context, id common.ChatID, includeStandard bool) ([]scoring.StatsMonth, error) {
	zone, err := NewScoringRepository(r.pool).chatTimezone(ctx, id)
	if err != nil {
		return nil, err
	}
	rows, err := executor(ctx, r.pool).Query(ctx, oddsActivity+`SELECT DISTINCT EXTRACT(YEAR FROM timezone($3,COALESCE(m.actual_started_at,m.scheduled_at)))::int AS year,EXTRACT(MONTH FROM timezone($3,COALESCE(m.actual_started_at,m.scheduled_at)))::int AS month FROM activity a JOIN match_poll p ON p.id=a.poll_id JOIN esport_match m ON m.id=p.match_id WHERE m.status='FINISHED' AND COALESCE(m.actual_started_at,m.scheduled_at) IS NOT NULL ORDER BY year DESC,month DESC`, id.Value, includeStandard, zone.String())
	if err != nil {
		return nil, err
	}
	return scanStatsMonths(rows)
}
func (r *OddsRepository) AvailableOddsEventIDs(ctx context.Context, id common.ChatID, includeStandard bool) ([]common.EventID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, oddsActivity+`SELECT m.event_id FROM activity a JOIN match_poll p ON p.id=a.poll_id JOIN esport_match m ON m.id=p.match_id WHERE m.status='FINISHED' GROUP BY m.event_id ORDER BY max(COALESCE(m.actual_started_at,m.scheduled_at)) DESC NULLS LAST, m.event_id`, id.Value, includeStandard)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []common.EventID{}
	for rows.Next() {
		var id common.EventID
		if err := rows.Scan(&id.Value); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
