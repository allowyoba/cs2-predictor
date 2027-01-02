package postgres

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/platform/common"
)

// ClusterLock implements common.ClusterLock via pg_try_advisory_lock /
// pg_advisory_unlock, keyed by AdvisoryLockKey(name)
// (see platform/common/javacompat.go).
type ClusterLock struct {
	pool      *pgxpool.Pool
	scheduled bool
}

func NewClusterLock(pool *pgxpool.Pool) *ClusterLock {
	return &ClusterLock{pool: pool}
}

// NewScheduledLock skips empty queue handlers without changing their polling interval.
func NewScheduledLock(pool *pgxpool.Pool) *ClusterLock {
	return &ClusterLock{pool: pool, scheduled: true}
}

func (l *ClusterLock) acquisitionSQL(name string) string {
	const acquire = "pg_try_advisory_lock($1)"
	const prefix = "SELECT " + writableSQL + ", "
	if !l.scheduled {
		return prefix + acquire
	}
	var ready string
	switch name {
	case "cs2predictor:apply-match-snapshots":
		ready = "EXISTS(SELECT FROM match_snapshot WHERE " + snapshotReady + ")"
	case "cs2predictor:event-reactions":
		ready = "EXISTS(SELECT FROM event_reaction WHERE NOT dead AND due_at<=now())"
	case "cs2predictor:outbox":
		// Include deferred and exhausted deliveries so inactive recipients still get cleaned up.
		ready = `EXISTS(SELECT FROM outbox_event WHERE published_at IS NULL AND discarded_at IS NULL)
 OR EXISTS(SELECT FROM outbox_recipient_hold WHERE until_at<=now())`
	case "cs2predictor:close-due-polls":
		ready = `EXISTS(SELECT FROM match_poll WHERE status='OPEN' AND closes_at<=now())
 OR EXISTS(SELECT FROM pending_poll_closure WHERE retry_at<=now())`
	case "cs2predictor:poll-reminders":
		ready = `EXISTS(SELECT FROM match_poll WHERE status='OPEN' AND reminded_at IS NULL AND telegram_poll_id IS NOT NULL)`
	case "cs2predictor:ai-predictor":
		// Interrupted attempts need recovery even after the last poll closes.
		ready = `EXISTS(SELECT FROM ai_prediction_attempt WHERE status='REQUESTED')
 OR EXISTS(SELECT FROM match_poll p WHERE ` + aiDeliveredPoll + " AND " + aiOptedIn + ")"
	case "cs2predictor:market-previews", "shadow-catalog:PROPLINE", "shadow-catalog:MOVIODDS", "shadow-catalog:ODDSLINK":
		ready = `EXISTS(SELECT FROM notification_preference n JOIN telegram_chat c ON c.id=n.subject_id
 WHERE n.scope='chat' AND n.kind='market_odds' AND n.enabled AND c.active AND
 (EXISTS(SELECT FROM event_subscription s WHERE s.chat_id=c.id AND s.active)
 OR EXISTS(SELECT FROM target_subscription ts WHERE ts.chat_id=c.id AND ts.active)))`
	case "cs2predictor:recover-poll-votes":
		ready = `EXISTS(SELECT FROM early_telegram_vote v JOIN match_poll p ON p.telegram_poll_id=v.telegram_poll_id
 WHERE p.status IN ('OPEN','CLOSED'))`
	default:
		return prefix + acquire
	}
	// CASE keeps the session lock out of the empty path. The owner still rechecks the queue.
	return prefix + "CASE WHEN " + ready + " THEN " + acquire + " ELSE false END"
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

	var acquired, primary bool
	if err := conn.QueryRow(ctx, l.acquisitionSQL(name), key).Scan(&primary, &acquired); err != nil {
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
	owner := &lockOwner{session: conn, cancel: cancel}
	if name == menuSetupLock {
		work = context.WithValue(work, menuOwnerKey{}, owner)
	}
	if name == "cs2predictor:outbox" {
		work = context.WithValue(work, outboxOwnerKey{}, owner)
	}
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
				if loss := owner.probe(ctx); loss != nil {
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
		loss := <-done
		owner.mu.Lock()
		owner.session = nil
		owner.mu.Unlock()
		if loss != nil {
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

type outboxOwnerKey struct{}

// One handle per acquisition, invalidated before the session returns to the pool.
type lockOwner struct {
	mu      sync.Mutex
	session *pgxpool.Conn
	cancel  context.CancelCauseFunc
}

func (l *lockOwner) probe(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.session == nil {
		return errLockSession
	}
	probe, finish := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer finish()
	var ok bool
	err := l.session.QueryRow(probe, "SELECT "+writableSQL).Scan(&ok)
	if err != nil || !ok {
		l.session = nil
		return errors.Join(errLockSession, err)
	}
	return nil
}

// Even a shutdown acknowledgement must use the backend holding the lock.
func (o *Outbox) deliveryWrite(ctx context.Context, query string, args ...any) error {
	owner, _ := ctx.Value(outboxOwnerKey{}).(*lockOwner)
	if owner == nil {
		_, err := executor(ctx, o.pool).Exec(ctx, query, args...)
		return err
	}
	return owner.write(ctx, query, args...)
}

func (owner *lockOwner) write(ctx context.Context, query string, args ...any) error {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.session == nil || InTransaction(ctx) {
		return errLockSession
	}
	_, err := owner.session.Exec(ctx, query, args...)
	if err != nil && owner.session.Conn().IsClosed() {
		owner.session = nil
		owner.cancel(errLockSession)
	}
	return err
}
