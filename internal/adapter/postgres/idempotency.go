package postgres

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/platform/common"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/jackc/pgx/v5/pgxpool"
)

// UpdateDeduplicator implements common.UpdateDeduplicator via
// processed_telegram_update's unique constraint + INSERT ... ON CONFLICT DO
// NOTHING.
type UpdateDeduplicator struct {
	pool *pgxpool.Pool
}

func NewUpdateDeduplicator(pool *pgxpool.Pool) *UpdateDeduplicator {
	return &UpdateDeduplicator{pool: pool}
}

func (d *UpdateDeduplicator) Claim(ctx context.Context, updateID int64) (bool, error) {
	return claimOnce(ctx, executor(ctx, d.pool),
		`INSERT INTO processed_telegram_update(update_id) VALUES ($1) ON CONFLICT DO NOTHING`, updateID)
}

func (d *UpdateDeduplicator) Release(ctx context.Context, updateID int64) error {
	_, err := d.pool.Exec(ctx, `DELETE FROM processed_telegram_update WHERE update_id = $1`, updateID)
	return err
}

func (d *UpdateDeduplicator) Begin(ctx context.Context, updateID int64, receivedAt *time.Time) (common.UpdateLease, error) {
	var claim common.UpdateLease
	err := d.pool.QueryRow(ctx, `
		INSERT INTO processed_telegram_update(update_id, lease_token, lease_until, first_received_at)
		VALUES ($1, $2, now() + interval '1 minute', $3)
		ON CONFLICT (update_id) DO UPDATE SET lease_token = excluded.lease_token,
			lease_until = excluded.lease_until, processed_at = now(),
			first_received_at = COALESCE(processed_telegram_update.first_received_at, excluded.first_received_at)
		WHERE processed_telegram_update.lease_until <= now()
		RETURNING lease_token, first_received_at`, updateID, uuid.New(), receivedAt).Scan(&claim.Token, &claim.FirstReceivedAt)
	if !errors.Is(err, pgx.ErrNoRows) {
		return claim, err
	}
	err = d.pool.QueryRow(ctx, `SELECT lease_until IS NULL FROM processed_telegram_update WHERE update_id=$1`, updateID).Scan(&claim.Completed)
	if errors.Is(err, pgx.ErrNoRows) {
		return common.UpdateLease{}, nil
	}
	return claim, err
}

func (d *UpdateDeduplicator) Finish(ctx context.Context, updateID int64, lease uuid.UUID, success bool) error {
	if !success {
		return d.releaseFailedUpdate(ctx, updateID, lease)
	}
	tag, err := d.pool.Exec(ctx, `
		UPDATE processed_telegram_update SET lease_token=NULL, lease_until=NULL, processed_at=now()
		WHERE update_id=$1 AND lease_token=$2`, updateID, lease)
	if err == nil && tag.RowsAffected() == 0 {
		return errors.New("telegram update lease lost")
	}
	return err
}

func (d *UpdateDeduplicator) releaseFailedUpdate(ctx context.Context, updateID int64, lease uuid.UUID) error {
	var released bool
	err := d.pool.QueryRow(ctx, `
		WITH vote AS (
			UPDATE processed_telegram_update SET lease_token=$3, lease_until=now()
			WHERE update_id=$1 AND lease_token=$2 AND first_received_at IS NOT NULL RETURNING 1
		), other AS (
			DELETE FROM processed_telegram_update
			WHERE update_id=$1 AND lease_token=$2 AND first_received_at IS NULL RETURNING 1
		)
		SELECT EXISTS(SELECT 1 FROM vote) OR EXISTS(SELECT 1 FROM other)`, updateID, lease, uuid.New()).Scan(&released)
	if err == nil && !released {
		return errors.New("telegram update lease lost")
	}
	return err
}
