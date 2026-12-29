package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"cs2predictor/internal/platform/common"
)

// The attempt must survive rollback of the surrounding publication transaction.
func (r *PredictionRepository) ClaimMatchPoll(ctx context.Context, id common.PollID) (string, error) {
	if !InTransaction(ctx) {
		return "", errors.New("poll delivery requires publication transaction")
	}
	claim, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var token string
	err := r.pool.QueryRow(claim, `INSERT INTO match_poll_attempt(poll_id)
 SELECT id FROM match_poll WHERE id=$1 AND status='OPEN' AND telegram_poll_id IS NULL AND telegram_message_id IS NULL
 ON CONFLICT DO NOTHING RETURNING token::text`, id.Value).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return token, err
}

func (r *PredictionRepository) FinishMatchPoll(ctx context.Context, id common.PollID, token string, confirmed bool) error {
	var db dbtx = r.pool
	if confirmed {
		// Commit the removal together with the Telegram IDs, odds and option bindings.
		if !InTransaction(ctx) {
			return errors.New("missing publication transaction")
		}
		db = executor(ctx, r.pool)
	}
	tag, err := db.Exec(ctx, `DELETE FROM match_poll_attempt WHERE poll_id=$1 AND token=$2::uuid`, id.Value, token)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("poll attempt changed")
	}
	return err
}
