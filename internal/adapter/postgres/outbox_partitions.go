package postgres

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// partitionLockTimeout caps the wait for partition maintenance's ACCESS EXCLUSIVE
// lock at two seconds. Even a pending lock can block new readers behind it, stalling
// delivery during pg_dump.
//
// A busy drop can wait for the next sweep; it isn't worth blocking the bot.
const partitionLockTimeout = "2s"

// outboxPartitionName is the shared "outbox_event_YYYYMMDD" naming scheme —
// DropOutboxPartitionIfEmpty identifies a partition by name alone, not by
// its declared range.
func outboxPartitionName(day time.Time) string {
	return "outbox_event_" + day.UTC().Format("20060102")
}

// isLockTimeout reports whether err is PostgreSQL's lock_not_available
// (55P03) — the statement gave up waiting rather than failing on its own
// merits.
func isLockTimeout(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

// EnsureOutboxPartition creates the day's partition if missing. Idempotent.
// A lock timeout is returned as an error: unlike a drop, a partition that
// never gets created eventually costs writes, so the caller should see it
// (and will retry on the next sweep).
func (r *RetentionRepository) EnsureOutboxPartition(ctx context.Context, day time.Time) error {
	day = day.UTC().Truncate(24 * time.Hour)
	next := day.AddDate(0, 0, 1)
	name := outboxPartitionName(day)
	var exists bool
	if err := r.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil || exists {
		return err
	}

	ident := pgx.Identifier{name}.Sanitize()
	from := day.Format(time.RFC3339)
	to := next.Format(time.RFC3339)
	return r.withLockTimeout(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE ONLY outbox_event IN ACCESS EXCLUSIVE MODE`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil || exists {
			return err
		}

		// PostgreSQL cannot attach a new range while the default partition holds its rows.
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE outbox_partition_rows ON COMMIT DROP AS
			WITH moved AS (
				DELETE FROM outbox_event_default WHERE occurred_at >= $1 AND occurred_at < $2 RETURNING *
			)
			SELECT * FROM moved`, day, next); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE `+ident+
			` PARTITION OF outbox_event FOR VALUES FROM ('`+from+`') TO ('`+to+`')`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO `+ident+` SELECT * FROM outbox_partition_rows`)
		return err
	})
}

// ListOutboxPartitionDaysBefore lists attached daily partitions in date order.
func (r *RetentionRepository) ListOutboxPartitionDaysBefore(ctx context.Context, cutoff time.Time) ([]time.Time, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid=i.inhrelid
		WHERE i.inhparent='outbox_event'::regclass ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var days []time.Time
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		date, ok := strings.CutPrefix(name, "outbox_event_")
		if !ok {
			continue
		}
		day, err := time.Parse("20060102", date)
		if err == nil && day.Before(cutoff) {
			days = append(days, day)
		}
	}
	return days, rows.Err()
}

// DropOutboxPartitionIfEmpty drops the day's partition only if it holds no
// rows. Reports whether it dropped anything; a missing partition, a
// non-empty one, and one whose lock is currently held elsewhere are all
// ordinary "not today" outcomes rather than errors.
func (r *RetentionRepository) DropOutboxPartitionIfEmpty(ctx context.Context, day time.Time) (bool, error) {
	name := outboxPartitionName(day)
	ident := pgx.Identifier{name}.Sanitize()

	var exists bool
	if err := r.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, nil
	}

	dropped := false
	err := r.withLockTimeout(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// An exclusive lock waiting in PostgreSQL's queue can stall new readers.
		if _, err := tx.Exec(ctx, `LOCK TABLE ONLY outbox_event IN ACCESS EXCLUSIVE MODE NOWAIT`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil || !exists {
			return err
		}
		if _, err := tx.Exec(ctx, `LOCK TABLE `+ident+` IN ACCESS EXCLUSIVE MODE NOWAIT`); err != nil {
			return err
		}
		var empty bool
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM `+ident+` LIMIT 1)`).Scan(&empty); err != nil || !empty {
			return err
		}
		_, err := tx.Exec(ctx, `DROP TABLE `+ident)
		dropped = err == nil
		return err
	})
	if isLockTimeout(err) {
		return false, nil
	}
	return dropped && err == nil, err
}

// withLockTimeout runs fn in a transaction that won't queue for a lock
// longer than partitionLockTimeout. SET LOCAL rather than a session-level
// SET, so the bound can't leak onto the next user of this pooled
// connection.
func (r *RetentionRepository) withLockTimeout(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '`+partitionLockTimeout+`'`); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
