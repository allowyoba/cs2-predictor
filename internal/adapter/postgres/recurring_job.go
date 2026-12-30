package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RecurringJob coalesces scans of durable state. Individual events belong in the outbox.
type RecurringJob struct {
	pool    *pgxpool.Pool
	name    string
	version int
}

var (
	ErrJobSuperseded = errors.New("recurring job lease lost")
	ErrJobExhausted  = errors.New("recurring job attempts exhausted")
)

func NewRecurringJob(pool *pgxpool.Pool, name string, version int) *RecurringJob {
	return &RecurringJob{pool: pool, name: name, version: version}
}

func (j *RecurringJob) Schedule(ctx context.Context) error {
	_, err := j.pool.Exec(ctx, `INSERT INTO recurring_job(name,schema_version,scheduled_at,available_at)
 VALUES ($1,$2,date_trunc('minute',statement_timestamp()),statement_timestamp())
 ON CONFLICT(name) DO UPDATE SET scheduled_at=excluded.scheduled_at,available_at=excluded.available_at,
 schema_version=excluded.schema_version,finished_at=NULL,attempts=0
 WHERE recurring_job.finished_at IS NOT NULL AND recurring_job.scheduled_at<excluded.scheduled_at
 AND recurring_job.schema_version<=excluded.schema_version`, j.name, j.version)
	return err
}

func (j *RecurringJob) claim(ctx context.Context) (int64, error) {
	var revision int64
	var exhausted bool
	err := j.pool.QueryRow(ctx, `UPDATE recurring_job SET
 revision=revision+1,attempts=least(attempts+1,3),
 lease_until=CASE WHEN attempts<3 THEN clock_timestamp()+interval '45 seconds' END,
 finished_at=CASE WHEN attempts=3 THEN clock_timestamp() END,
 failed_at=CASE WHEN attempts=3 THEN clock_timestamp() ELSE failed_at END,
 failed_runs=failed_runs+CASE WHEN attempts=3 THEN 1 ELSE 0 END
 WHERE name=$1 AND schema_version=$2 AND finished_at IS NULL AND available_at<=statement_timestamp()
 AND (lease_until IS NULL OR lease_until<=statement_timestamp())
 RETURNING revision,finished_at IS NOT NULL`, j.name, j.version).Scan(&revision, &exhausted)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if exhausted {
		return 0, ErrJobExhausted
	}
	return revision, err
}

// Run accepts only transactional database work using the callback context.
func (j *RecurringJob) Run(ctx context.Context, work func(context.Context) (int, error)) (bool, int, error) {
	if InTransaction(ctx) {
		return false, 0, errors.New("job requires independent transaction")
	}
	revision, err := j.claim(ctx)
	if err != nil || revision == 0 {
		return false, 0, err
	}
	run, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var count int
	err = RunInTx(run, j.pool, func(tx context.Context) error {
		n, err := work(tx)
		if err != nil {
			return err
		}
		tag, err := executor(tx, j.pool).Exec(tx, `UPDATE recurring_job SET finished_at=clock_timestamp(),lease_until=NULL
 WHERE name=$1 AND revision=$2 AND lease_until>clock_timestamp()`, j.name, revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrJobSuperseded
		}
		count = n
		return nil
	})
	if err == nil {
		return true, count, nil
	}
	if errors.Is(err, ErrJobSuperseded) {
		return true, 0, err
	}
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	_, releaseErr := j.pool.Exec(cleanup, `UPDATE recurring_job SET lease_until=NULL,
 available_at=clock_timestamp()+attempts*interval '10 seconds'
 WHERE name=$1 AND revision=$2 AND lease_until>clock_timestamp()`, j.name, revision)
	return true, 0, errors.Join(err, releaseErr)
}
