package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"cs2predictor/internal/platform/common"
)

type PandaScoreBudget struct {
	pool *pgxpool.Pool
}

func NewPandaScoreBudget(pool *pgxpool.Pool) *PandaScoreBudget {
	return &PandaScoreBudget{pool: pool}
}

func (b *PandaScoreBudget) Reserve(ctx context.Context, tokenHash string, deadlineCheck bool) (bool, error) {
	// Commit separately from business work: a failed sync still spent its request.
	tx, err := b.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	key := common.AdvisoryLockKey("pandascore-budget:" + tokenHash)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", key); err != nil {
		return false, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pandascore_request WHERE token_hash=$1 AND requested_at <= $2`, tokenHash, now.Add(-time.Hour)); err != nil {
		return false, err
	}

	var total, regular int
	var blocked bool
	if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE NOT deadline_check),
		EXISTS(SELECT 1 FROM pandascore_cooldown WHERE token_hash=$1 AND until_at>$2)
		FROM pandascore_request WHERE token_hash=$1`, tokenHash, now).Scan(&total, &regular, &blocked); err != nil {
		return false, err
	}
	if blocked || total >= 900 || (!deadlineCheck && regular >= 800) || (deadlineCheck && total-regular >= 100) {
		return false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pandascore_request VALUES ($1,$2,$3)`, tokenHash, now, deadlineCheck); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (b *PandaScoreBudget) Cooldown(ctx context.Context, tokenHash string, until time.Time) error {
	_, err := b.pool.Exec(ctx, `INSERT INTO pandascore_cooldown VALUES ($1,$2)
		ON CONFLICT (token_hash) DO UPDATE SET until_at=GREATEST(pandascore_cooldown.until_at,excluded.until_at)`, tokenHash, until)
	if err != nil {
		return fmt.Errorf("save PandaScore cooldown: %w", err)
	}
	return nil
}
