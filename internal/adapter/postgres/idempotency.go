package postgres

import (
	"context"
	"errors"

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

func (d *UpdateDeduplicator) Begin(ctx context.Context, updateID int64) (uuid.UUID, bool, error) {
	lease := uuid.New()
	var claimed uuid.UUID
	err := d.pool.QueryRow(ctx, `
		INSERT INTO processed_telegram_update(update_id, lease_token, lease_until)
		VALUES ($1, $2, now() + interval '1 minute')
		ON CONFLICT (update_id) DO UPDATE SET lease_token = excluded.lease_token,
			lease_until = excluded.lease_until, processed_at = now()
		WHERE processed_telegram_update.lease_until <= now()
		RETURNING lease_token`, updateID, lease).Scan(&claimed)
	if err == nil {
		return claimed, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, err
	}
	var completed bool
	err = d.pool.QueryRow(ctx, `SELECT lease_until IS NULL FROM processed_telegram_update WHERE update_id=$1`, updateID).Scan(&completed)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	return uuid.Nil, completed, err
}

func (d *UpdateDeduplicator) Finish(ctx context.Context, updateID int64, lease uuid.UUID, success bool) error {
	query := `DELETE FROM processed_telegram_update WHERE update_id=$1 AND lease_token=$2`
	if success {
		query = `UPDATE processed_telegram_update SET lease_token=NULL, lease_until=NULL, processed_at=now()
			WHERE update_id=$1 AND lease_token=$2`
	}
	tag, err := d.pool.Exec(ctx, query, updateID, lease)
	if err == nil && tag.RowsAffected() == 0 {
		return errors.New("telegram update lease lost")
	}
	return err
}
