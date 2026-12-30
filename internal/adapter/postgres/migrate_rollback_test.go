//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	pg "cybersport-predictor/internal/adapter/postgres"
)

// Every migration in this repository writes a Down section, and until this
// test existed not one of them had ever been executed. A rollback nobody
// has run is prose: it is discovered to be broken in the middle of an
// incident, which is the one moment there is no time to fix it.
//
// The cycle here is up → all the way down → up again, which catches the
// three things that go wrong: a Down that doesn't parse, a Down
// that leaves an object behind and makes the second Up collide with it,
// and a Down that drops something a later migration still depends on.
func TestMigrations_RollBackAndReapplyCleanly(t *testing.T) {
	ctx := context.Background()
	container, err := tcpostgres.Run(ctx, "postgres:17-alpine",
		tcpostgres.WithDatabase("cs2predictor"),
		tcpostgres.WithUsername("cs2predictor"),
		tcpostgres.WithPassword("cs2predictor"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if pg.CheckSchema(ctx, pool) == nil {
		t.Fatal("empty database accepted")
	}
	start := make(chan struct{})
	results := make(chan error, 3)
	for range 3 {
		go func() { <-start; results <- pg.Migrate(ctx, dsn) }()
	}
	close(start)
	for range 3 {
		if err := <-results; err != nil {
			t.Errorf("concurrent startup: %v", err)
		}
	}
	if t.Failed() {
		return
	}
	if err := pg.Migrate(ctx, dsn+"&default_transaction_read_only=on"); err == nil {
		t.Fatal("read-only startup accepted")
	}
	if err := pg.CheckSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "DELETE FROM goose_db_version WHERE version_id=(SELECT min(version_id) FROM goose_db_version WHERE version_id>0)"); err != nil {
		t.Fatal(err)
	}
	if pg.CheckSchema(ctx, tx) == nil {
		t.Fatal("gap accepted")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	checkMigrationLock(t, ctx, dsn)
	applied := migrationVersion(t, ctx, dsn)
	if applied == 0 {
		t.Fatal("expected the schema to be migrated before rolling it back")
	}

	// Down to the floor: a few early migrations are deliberately
	// forward-only (see pg.LastIrreversibleVersion), and everything above
	// them is expected to undo itself.
	floor, err := pg.LastIrreversibleVersion()
	if err != nil {
		t.Fatal(err)
	}
	if floor >= applied {
		t.Fatalf("nothing reversible to test: floor %d, applied %d", floor, applied)
	}
	if err := pg.MigrateDownTo(ctx, dsn, floor); err != nil {
		t.Fatalf("rolling back to %d: %v", floor, err)
	}
	if got := migrationVersion(t, ctx, dsn); got != floor {
		t.Fatalf("schema version after rollback = %d, want %d", got, floor)
	}

	if err := pg.Migrate(ctx, dsn); err != nil {
		t.Fatalf("re-applying after a rollback: %v", err)
	}
	if got := migrationVersion(t, ctx, dsn); got != applied {
		t.Fatalf("schema version after re-applying = %d, want %d", got, applied)
	}
}

// migrationVersion reads goose's own record of where the schema is.
func migrationVersion(t *testing.T, ctx context.Context, dsn string) int64 {
	t.Helper()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()

	var version int64
	err = pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version WHERE is_applied`).Scan(&version)
	if err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	return version
}

func checkMigrationLock(t *testing.T, ctx context.Context, dsn string) {
	t.Helper()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	lock := pg.NewClusterLock(pool)
	held, err := lock.Execute(ctx, "cs2predictor:schema", func(context.Context) error {
		wait, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		if err := pg.Migrate(wait, dsn); err == nil || wait.Err() == nil {
			t.Fatal("migration bypassed the held session lock")
		}
		return nil
	})
	if !held || err != nil {
		t.Fatalf("lock acquisition failed: %v", err)
	}
	retry, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pg.Migrate(retry, dsn); err != nil {
		t.Fatalf("retry after canceled migration: %v", err)
	}
}
