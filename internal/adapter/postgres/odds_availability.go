package postgres

import (
	"context"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

// Standard activity includes every native prediction; odds-only activity requires a valid settled snapshot.
const oddsActivity = `WITH activity AS (
 SELECT v.poll_id FROM prediction_vote v JOIN match_poll p ON p.id=v.poll_id JOIN esport_match m ON m.id=p.match_id LEFT JOIN poll_odds_policy op ON op.poll_id=p.id
 WHERE p.chat_id=$1 AND ($2 OR ((op.mode IS NULL OR op.mode IN ('WAIT','LATE','INSTANT')) AND EXISTS(SELECT 1 FROM poll_odds_snapshot os JOIN match_settlement ms ON ms.poll_id=os.poll_id WHERE os.poll_id=p.id AND p.status<>'CANCELLED' AND os.format_kind=m.series_kind AND os.format_size=m.series_size)))
 UNION SELECT v.poll_id FROM odds_prediction_vote v JOIN match_poll p ON p.id=v.poll_id JOIN esport_match m ON m.id=p.match_id JOIN poll_odds_policy op ON op.poll_id=p.id JOIN poll_odds_snapshot os ON os.poll_id=p.id JOIN match_settlement ms ON ms.poll_id=p.id
 WHERE p.chat_id=$1 AND op.mode='SEPARATE' AND p.status<>'CANCELLED' AND os.format_kind=m.series_kind AND os.format_size=m.series_size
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
	rows, err := executor(ctx, r.pool).Query(ctx, oddsActivity+`SELECT m.event_id FROM activity a JOIN match_poll p ON p.id=a.poll_id JOIN esport_match m ON m.id=p.match_id WHERE m.status='FINISHED' GROUP BY m.event_id ORDER BY max(COALESCE(m.actual_started_at,m.scheduled_at)) DESC NULLS LAST`, id.Value, includeStandard)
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
