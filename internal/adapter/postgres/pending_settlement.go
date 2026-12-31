package postgres

import (
	"context"

	"cybersport-predictor/internal/domain/scoring"

	"cybersport-predictor/internal/platform/common"
)

func (r *CompetitionRepository) QueueMatchSettlement(ctx context.Context, id common.MatchID, resultChanged bool) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `
		WITH dirty AS (
			UPDATE match_settlement s SET needs_vote_recount=true
			FROM match_poll p
			WHERE $2 AND p.match_id=$1 AND p.id=s.poll_id AND p.status<>'CANCELLED'
			  AND NOT s.needs_vote_recount
			  AND `+pollMatchesResultTeams+`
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

func (r *CompetitionRepository) SettlementDue(ctx context.Context) (bool, error) {
	var due bool
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT EXISTS(SELECT FROM pending_match_settlement WHERE retry_at<=now())`).Scan(&due)
	return due, err
}

func (r *CompetitionRepository) ClaimPendingSettlements(ctx context.Context, limit int) ([]scoring.PendingSettlement, error) {
	return r.claimSettlements(ctx, limit, false)
}

func (r *CompetitionRepository) ClaimAgedClosedSettlement(ctx context.Context) ([]scoring.PendingSettlement, error) {
	return r.claimSettlements(ctx, 1, true)
}

func (r *CompetitionRepository) claimSettlements(ctx context.Context, limit int, closedOnly bool) ([]scoring.PendingSettlement, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH due AS (
			SELECT q.match_id FROM pending_match_settlement q
			WHERE q.retry_at <= now() AND (NOT $2::boolean OR (
              q.enqueued_at<=now()-interval '1 minute'
              AND EXISTS(SELECT 1 FROM esport_match m WHERE m.id=q.match_id AND m.status='FINISHED'
                  AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL)
              AND NOT EXISTS(SELECT 1 FROM match_poll p WHERE p.match_id=q.match_id AND p.status='OPEN')
            ))
            ORDER BY q.retry_at,q.enqueued_at,q.match_id LIMIT $1
			FOR UPDATE OF q SKIP LOCKED
		)
		UPDATE pending_match_settlement p SET retry_at=now()+interval '1 minute', generation=DEFAULT
		FROM due WHERE p.match_id=due.match_id RETURNING p.match_id, p.generation`, limit, closedOnly)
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

// Reuse the published team binding, including verified provider aliases.
const unsettledPublishedPolls = `
 SELECT p.id AS poll_id,p.match_id, CASE WHEN s.poll_id IS NULL THEN COALESCE(m.result_observed_at,m.finished_at,m.updated_at) ELSE now() END AS observed,
        (` + pollMatchesResultTeams + `) AS teams_match,
        (m.first_score>=0 AND m.second_score>=0 AND (m.first_score>0 OR m.second_score>0)) IS TRUE AS scored
 FROM match_poll p
 JOIN esport_match m ON m.id=p.match_id
 LEFT JOIN match_settlement s ON s.poll_id=p.id
 WHERE p.status<>'CANCELLED' AND p.telegram_message_id IS NOT NULL AND m.status='FINISHED'
   AND (s.poll_id IS NULL OR s.needs_vote_recount OR p.status='OPEN' OR
        p.telegram_poll_id IN (SELECT telegram_poll_id FROM early_telegram_vote))`

// RecoverMissingSettlements only restores lost work. A live lease and its
// generation must survive a concurrent sweep or vote recount.
func (r *CompetitionRepository) RecoverMissingSettlements(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	tag, err := executor(ctx, r.pool).Exec(ctx, `
  INSERT INTO pending_match_settlement(match_id,enqueued_at)
  SELECT u.match_id,least(now(),min(u.observed))
  -- OFFSET 0 keeps team checks from being pushed down to already settled polls.
  FROM (`+unsettledPublishedPolls+` OFFSET 0) u
  WHERE u.teams_match AND u.scored
    AND NOT EXISTS (SELECT 1 FROM pending_match_settlement q WHERE q.match_id=u.match_id)
  GROUP BY u.match_id ORDER BY min(u.observed), u.match_id LIMIT $1
  ON CONFLICT (match_id) DO NOTHING`, limit)
	return int(tag.RowsAffected()), err
}
