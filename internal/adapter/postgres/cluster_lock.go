package postgres

import (
	"context"
	"errors"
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

func (l *ClusterLock) Execute(ctx context.Context, name string, action func(ctx context.Context) error) (held bool, result error) {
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

	const writable = "NOT pg_is_in_recovery() AND current_setting('transaction_read_only') = 'off'"
	var acquired, primary bool
	if err := conn.QueryRow(ctx, "SELECT "+writable+", pg_try_advisory_lock($1)", key).Scan(&primary, &acquired); err != nil {
		discard()
		return false, err
	}
	if !primary {
		discard()
		return false, errLockSession
	}
	if !acquired {
		return false, nil
	}

	work, cancel := context.WithCancelCause(ctx)
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				done <- nil
				return
			case <-ticker.C:
				probe, finish := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				var ok bool
				err := conn.QueryRow(probe, "SELECT "+writable).Scan(&ok)
				finish()
				if err != nil || !ok {
					loss := errors.Join(errLockSession, err)
					cancel(loss)
					done <- loss
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		defer cancel(nil)
		// Only one goroutine may use the session at a time.
		if loss := <-done; loss != nil {
			discard()
			result = errors.Join(result, loss)
			return
		}
		cleanup, finish := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer finish()
		var unlocked bool
		if err := conn.QueryRow(cleanup, `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err != nil || !unlocked {
			discard()
			result = errors.Join(result, errLockSession, err)
		}
	}()
	return true, action(work)
}

var errLockSession = errors.New("advisory lock session unavailable or read-only")
