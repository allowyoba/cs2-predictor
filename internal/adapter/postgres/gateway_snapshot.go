package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/platform/common"
)

// The transaction owns both the calculation and publication. A waiter must
// read in a separate statement after acquiring the lock to see the commit.
func gatewaySnapshot[T any](ctx context.Context, pool *pgxpool.Pool, name string, period time.Duration, read func(context.Context, time.Time) (T, error)) (T, error) {
	var result T
	err := RunInTx(ctx, pool, func(ctx context.Context) error {
		db := executor(ctx, pool)
		if _, err := db.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", common.AdvisoryLockKey("cs2predictor:gateway-snapshot:"+name)); err != nil {
			return err
		}
		var at time.Time
		var cached *T
		err := db.QueryRow(ctx, `SELECT now(),(SELECT payload FROM gateway_snapshot
 WHERE name=$1 AND sampled_at<=clock_timestamp() AND sampled_at>=date_bin($2::interval,now(),'epoch'::timestamptz))`, name, period).Scan(&at, &cached)
		if err != nil {
			return err
		}
		if cached != nil {
			result = *cached
			return nil
		}
		result, err = read(ctx, at.UTC())
		if err != nil {
			return err
		}
		tag, err := db.Exec(ctx, `INSERT INTO gateway_snapshot(name,sampled_at,payload) VALUES ($1,$2,$3)
 ON CONFLICT(name) DO UPDATE SET sampled_at=excluded.sampled_at,payload=excluded.payload
 WHERE gateway_snapshot.sampled_at<excluded.sampled_at`, name, at, result)
		if err == nil && tag.RowsAffected() != 1 {
			return errors.New("stale gateway snapshot")
		}
		return err
	})
	return result, err
}
