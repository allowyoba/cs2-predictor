package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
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

// Keep evidence even if the transaction binding the draft later rolls back.
func (r *PredictionRepository) RecordMatchPollReceipt(ctx context.Context, id common.PollID, token, telegramID string, messageID int64, pub *prediction.Publication) error {
	tag, err := r.pool.Exec(ctx, `UPDATE match_poll_attempt
 SET telegram_poll_id=$3, telegram_message_id=$4, acknowledged_at=clock_timestamp(), publication=$5
 WHERE poll_id=$1 AND token=$2::uuid AND acknowledged_at IS NULL`, id.Value, token, telegramID, messageID, pub)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("poll receipt ownership changed")
	}
	return err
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
	tag, err := db.Exec(ctx, `DELETE FROM match_poll_attempt WHERE poll_id=$1 AND token=$2::uuid AND ($3 OR acknowledged_at IS NULL)`, id.Value, token, confirmed)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("poll attempt changed")
	}
	return err
}
