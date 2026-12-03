package postgres

import (
	"context"

	"cs2predictor/internal/platform/common"
)

func (r *CompetitionRepository) QueueOpenPollSettlement(ctx context.Context, id common.MatchID) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `
		INSERT INTO pending_match_settlement(match_id)
		SELECT $1::uuid WHERE EXISTS (
			SELECT 1 FROM match_poll WHERE match_id=$1 AND status='OPEN'
		) ON CONFLICT DO NOTHING`, id.Value)
	return err
}

func (r *CompetitionRepository) ClaimPendingSettlements(ctx context.Context) ([]common.MatchID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH due AS (
			SELECT match_id FROM pending_match_settlement
			WHERE retry_at <= now() ORDER BY retry_at, match_id LIMIT 32
			FOR UPDATE SKIP LOCKED
		)
		UPDATE pending_match_settlement p SET retry_at=now()+interval '1 minute'
		FROM due WHERE p.match_id=due.match_id RETURNING p.match_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []common.MatchID
	for rows.Next() {
		var id common.MatchID
		if err := rows.Scan(&id.Value); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *CompetitionRepository) ClearPendingSettlement(ctx context.Context, id common.MatchID) error {
	_, err := executor(ctx, r.pool).Exec(ctx, "DELETE FROM pending_match_settlement WHERE match_id=$1", id.Value)
	return err
}
