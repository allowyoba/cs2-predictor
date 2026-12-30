package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// ClaimRosterTeams commits the scan cursor before network I/O. It survives worker restarts.
func (r *RosterRepository) ClaimRosterTeams(ctx context.Context, events []common.EventID, limit int, interval time.Duration) (map[competition.GameCode][]competition.Team, error) {
	if len(events) == 0 {
		return nil, nil
	}
	if limit < 1 || interval <= 0 {
		return nil, errors.New("invalid roster refresh policy")
	}
	ids := make([]uuid.UUID, len(events))
	for i, id := range events {
		ids[i] = id.Value
	}
	rows, err := r.pool.Query(ctx, `WITH eligible AS (
 SELECT DISTINCT t.game_id,t.id,t.external_id
 FROM esport_match m JOIN tournament_event e ON e.id=m.event_id
 JOIN match_team mt ON mt.match_id=m.id JOIN team t ON t.id=mt.team_id AND t.game_id=e.game_id
 LEFT JOIN roster_refresh r ON r.game_id=t.game_id
 WHERE m.event_id=ANY($1::uuid[]) AND t.external_id<>''
 AND (r.next_at IS NULL OR r.next_at<=statement_timestamp())
 AND (m.status IN ('NOT_STARTED','RUNNING') OR (m.status='POSTPONED' AND m.scheduled_at>statement_timestamp() AND m.actual_started_at IS NULL))
 ), chosen AS (
 SELECT * FROM (
 SELECT e.*,row_number() OVER(PARTITION BY e.game_id ORDER BY e.id<=r.last_team,e.id) AS seq
 FROM eligible e LEFT JOIN roster_refresh r ON r.game_id=e.game_id
 ) ranked WHERE seq<=$2
 ), claimed AS (
 INSERT INTO roster_refresh(game_id,last_team,next_at)
 SELECT DISTINCT ON(game_id) game_id,id,statement_timestamp()+$3::interval FROM chosen ORDER BY game_id,seq DESC
 ON CONFLICT(game_id) DO UPDATE SET last_team=excluded.last_team,next_at=excluded.next_at
 WHERE roster_refresh.next_at<=statement_timestamp()
 RETURNING game_id
 )
 SELECT g.code,t.id,t.external_id FROM claimed c JOIN chosen t USING(game_id)
 JOIN game g ON g.id=c.game_id ORDER BY g.code,t.seq`, ids, limit, interval)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[competition.GameCode][]competition.Team{}
	for rows.Next() {
		var game competition.GameCode
		var t competition.Team
		if err := rows.Scan(&game, &t.ID.Value, &t.ExternalID); err != nil {
			return nil, err
		}
		result[game] = append(result[game], t)
	}
	return result, rows.Err()
}
