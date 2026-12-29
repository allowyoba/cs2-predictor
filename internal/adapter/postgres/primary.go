package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const writableSQL = "NOT pg_is_in_recovery() AND NOT current_setting('transaction_read_only')::boolean"

// RequirePrimary checks the same physical session that will serve the caller.
func RequirePrimary(ctx context.Context, conn *pgx.Conn) error {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var writable bool
	if err := conn.QueryRow(probe, "SELECT "+writableSQL).Scan(&writable); err != nil {
		return err
	}
	if !writable {
		return errors.New("database requires writable primary")
	}
	return nil
}

type PrimaryProbe struct{ Pool *pgxpool.Pool }

func (p PrimaryProbe) Ping(ctx context.Context) error {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := p.Pool.Acquire(probe)
	if err != nil {
		return err
	}
	if err = RequirePrimary(probe, conn.Conn()); err != nil {
		// A demoted primary may still accept reads on existing connections.
		session := conn.Hijack()
		_ = session.Close(probe)
		return err
	}
	conn.Release()
	return nil
}
