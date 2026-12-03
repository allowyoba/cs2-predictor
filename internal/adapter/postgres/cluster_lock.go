package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"cs2predictor/internal/platform/common"
)

// ClusterLock implements common.ClusterLock via pg_try_advisory_lock /
// pg_advisory_unlock, keyed by AdvisoryLockKey(name)
// (see platform/common/javacompat.go).
type ClusterLock struct {
	pool *pgxpool.Pool
}

func NewClusterLock(pool *pgxpool.Pool) *ClusterLock {
	return &ClusterLock{pool: pool}
}

func (l *ClusterLock) Execute(ctx context.Context, name string, action func(ctx context.Context) error) (bool, error) {
	key := common.AdvisoryLockKey(name)

	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer func() {
		if conn != nil {
			conn.Release()
		}
	}()

	discard := func() {
		session := conn.Hijack()
		conn = nil
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = session.Close(closeCtx)
	}

	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&acquired); err != nil {
		discard()
		return false, err
	}
	if !acquired {
		return false, nil
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		var unlocked bool
		if err := conn.QueryRow(cleanup, `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err != nil || !unlocked {
			discard()
		}
	}()

	if err := action(ctx); err != nil {
		return true, err
	}
	return true, nil
}
