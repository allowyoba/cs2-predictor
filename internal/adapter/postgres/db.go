// Package postgres implements every domain persistence port against a
// single Postgres database (see migrations/ and each repository file's doc
// comment for the specific queries used).
package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// dbtx is satisfied by both *pgxpool.Pool and pgx.Tx, letting every
// repository method run either against the pool directly or inside an
// active transaction pulled from ctx via WithTx — without repository
// constructors needing to know which.
type dbtx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

type txKey struct{}

// WithTx returns a context carrying tx, so repository calls made with the
// returned context run inside it instead of auto-committing individually.
// Used to give application services (result settlement, event completion)
// atomicity between a domain write and Outbox.Enqueue.
func WithTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, txKey{}, tx)
}

// InTransaction reports whether repository operations share one connection.
func InTransaction(ctx context.Context) bool {
	_, ok := ctx.Value(txKey{}).(pgx.Tx)
	return ok
}

func executor(ctx context.Context, pool *pgxpool.Pool) dbtx {
	if tx, ok := ctx.Value(txKey{}).(pgx.Tx); ok {
		return tx
	}
	return pool
}

// claimOnce runs an idempotent "claim" INSERT ... ON CONFLICT DO NOTHING and
// reports whether THIS call was the one that inserted the row —
// the shared implementation behind every exactly-once claim in this package
// (Telegram update dedup, scheduled digest markers, ...), so each caller
// only needs to supply its own table/conflict-target SQL and args.
func claimOnce(ctx context.Context, ex dbtx, sql string, args ...any) (bool, error) {
	tag, err := ex.Exec(ctx, sql, args...)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RunInTx begins a transaction, runs fn with a context that routes every
// repository call in fn to that transaction, and commits iff fn returns nil
// (rolling back otherwise).
func RunInTx(ctx context.Context, pool *pgxpool.Pool, fn func(ctx context.Context) error) error {
	if _, ok := ctx.Value(txKey{}).(pgx.Tx); ok {
		return fn(ctx)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	return runTransaction(ctx, tx, fn)
}

func runTransaction(ctx context.Context, tx pgx.Tx, fn func(context.Context) error) error {
	committed := false
	defer func() {
		if committed {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if err := fn(WithTx(ctx, tx)); err != nil {
		return err
	}
	err := tx.Commit(ctx)
	committed = err == nil
	return err
}

// A vote or settlement may arrive between the sections of a single screen.
func readSnapshot(ctx context.Context, pool *pgxpool.Pool, fn func(context.Context) error) error {
	if InTransaction(ctx) {
		return fn(ctx)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	return runTransaction(ctx, tx, fn)
}
