package postgres

import (
	"context"

	"cs2predictor/internal/domain/scoring"

	"cs2predictor/internal/platform/common"
)

func (r *CompetitionRepository) QueueMatchSettlement(ctx context.Context, id common.MatchID, resultChanged bool) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `
		WITH dirty AS (
			UPDATE match_settlement s SET needs_vote_recount=true
			FROM match_poll p
			WHERE $2 AND p.match_id=$1 AND p.id=s.poll_id AND p.status<>'CANCELLED'
			  AND NOT s.needs_vote_recount
			  AND (p.first_team_id IS NULL OR p.second_team_id IS NULL OR EXISTS (
			      SELECT 1 FROM match_team a JOIN match_team b ON b.match_id=a.match_id AND b.position<>a.position
			      WHERE a.match_id=p.match_id AND a.team_id=p.first_team_id AND b.team_id=p.second_team_id
			  ))
		)
		INSERT INTO pending_match_settlement(match_id)
		SELECT $1::uuid WHERE EXISTS (
			SELECT 1 FROM match_poll p
			WHERE p.match_id=$1 AND p.status<>'CANCELLED'
			  AND ($2 OR p.status='OPEN' OR NOT EXISTS (
			      SELECT 1 FROM match_settlement s WHERE s.poll_id=p.id AND NOT s.needs_vote_recount
			  ))
		) ON CONFLICT (match_id) DO UPDATE
		SET generation=excluded.generation, retry_at=now()
		WHERE $2`, id.Value, resultChanged)
	return err
}

func (r *CompetitionRepository) ClaimPendingSettlements(ctx context.Context, limit int) ([]scoring.PendingSettlement, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH due AS (
			SELECT match_id FROM pending_match_settlement
			WHERE retry_at <= now() ORDER BY retry_at, match_id LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE pending_match_settlement p SET retry_at=now()+interval '1 minute', generation=DEFAULT
		FROM due WHERE p.match_id=due.match_id RETURNING p.match_id, p.generation`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []scoring.PendingSettlement
	for rows.Next() {
		var item scoring.PendingSettlement
		if err := rows.Scan(&item.MatchID.Value, &item.Generation); err != nil {
			return nil, err
		}
		pending = append(pending, item)
	}
	return pending, rows.Err()
}

func (r *CompetitionRepository) ClearPendingSettlement(ctx context.Context, item scoring.PendingSettlement) error {
	_, err := executor(ctx, r.pool).Exec(ctx, "DELETE FROM pending_match_settlement WHERE match_id=$1 AND generation=$2", item.MatchID.Value, item.Generation)
	return err
}

func (r *PredictionRepository) QueueVoteRecount(ctx context.Context, id common.PollID) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `
		WITH dirty AS (
			UPDATE match_settlement SET needs_vote_recount=true
			WHERE poll_id=$1 RETURNING poll_id
		)
		INSERT INTO pending_match_settlement(match_id)
		SELECT p.match_id FROM dirty d JOIN match_poll p ON p.id=d.poll_id
		ON CONFLICT (match_id) DO UPDATE SET generation=excluded.generation, retry_at=now()`, id.Value)
	return err
}
