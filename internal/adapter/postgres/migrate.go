package postgres

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/platform/common"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed all:migrations
var migrationsFS embed.FS

const migrationsDir = "migrations"

// Lock the session before goose inspects or creates its version table.
func lockMigrationSession(ctx context.Context, conn *pgx.Conn) error {
	wait, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	err := RequirePrimary(wait, conn)
	if err == nil {
		_, err = conn.Exec(wait, "SELECT pg_advisory_lock($1)", common.AdvisoryLockKey("cs2predictor:schema"))
	}
	if err != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		_ = conn.Close(cleanup)
	}
	return err
}

func migrateSchema(ctx context.Context, dsn string, downTo *int64) error {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("invalid migration connection configuration")
	}
	// Each new physical session must take the lock. Closing the private pool releases it.
	db := stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(lockMigrationSession))
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	files, err := fs.Sub(migrationsFS, migrationsDir)
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, files, goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return fmt.Errorf("prepare migrations: %w", err)
	}
	if downTo != nil {
		_, err = provider.DownTo(ctx, *downTo)
		return err
	}
	if _, err = provider.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	pending, err := provider.HasPending(ctx)
	if err != nil {
		return fmt.Errorf("verify schema: %w", err)
	}
	if pending {
		return fmt.Errorf("schema still has pending migrations")
	}
	return nil
}

func Migrate(ctx context.Context, dsn string) error {
	return migrateSchema(ctx, dsn, nil)
}

func MigrateDownTo(ctx context.Context, dsn string, version int64) error {
	return migrateSchema(ctx, dsn, &version)
}

// LastIrreversibleVersion is the newest migration that declares no Down
// section — the floor a rollback can reach.
//
// A handful of early migrations (and the outbox partitioning one) are
// deliberately forward-only: undoing them would mean dropping the whole
// schema or rebuilding a partitioned table from an unpartitioned one, and
// nobody is doing either during an incident. Everything above this line is
// expected to roll back cleanly, and the rollback test holds it to that.
func LastIrreversibleVersion() (int64, error) {
	entries, err := migrationsFS.ReadDir(migrationsDir)
	if err != nil {
		return 0, err
	}
	var floor int64
	for _, entry := range entries {
		body, err := migrationsFS.ReadFile(migrationsDir + "/" + entry.Name())
		if err != nil {
			return 0, err
		}
		if hasDownStatements(string(body)) {
			continue
		}
		version, err := strconv.ParseInt(strings.SplitN(entry.Name(), "_", 2)[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("migration %q has no version prefix: %w", entry.Name(), err)
		}
		if version > floor {
			floor = version
		}
	}
	return floor, nil
}

// hasDownStatements reports whether a migration's Down section contains
// anything but comments and blank lines.
func hasDownStatements(body string) bool {
	_, down, found := strings.Cut(body, "-- +goose Down")
	if !found {
		return false
	}
	for _, line := range strings.Split(down, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "--") {
			return true
		}
	}
	return false
}

// CheckSchema permits additive upgrades but rejects gaps even below the latest version.
func CheckSchema(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) error {
	entries, err := migrationsFS.ReadDir(migrationsDir)
	if err != nil {
		return err
	}
	required := make([]int64, 0, len(entries))
	for _, entry := range entries {
		version, err := strconv.ParseInt(strings.SplitN(entry.Name(), "_", 2)[0], 10, 64)
		if err != nil {
			return err
		}
		required = append(required, version)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var missing int64
	err = db.QueryRow(ctx, `SELECT COALESCE(min(v),0) FROM unnest($1::bigint[]) AS versions(v)
	WHERE NOT COALESCE((SELECT is_applied FROM goose_db_version WHERE version_id=v ORDER BY id DESC LIMIT 1), false)`, required).Scan(&missing)
	if err != nil {
		return fmt.Errorf("cannot verify migration history (%T)", err)
	}
	if missing != 0 {
		return fmt.Errorf("required migration %d missing, run migrate first", missing)
	}
	return nil
}
