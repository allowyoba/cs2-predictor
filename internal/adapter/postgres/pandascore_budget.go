package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/platform/common"
)

// Number actual reservations, not sequence gaps from aborted transactions.
const pandaScoreWindow = `
 SELECT count(*) FILTER(WHERE NOT deadline_check) AS regular,
        count(*) FILTER(WHERE deadline_check) AS urgent,
        count(*) FILTER(WHERE outstanding) AS outstanding,
        min(remaining-newer-overlap) AS available
 FROM (SELECT deadline_check, remaining, outstanding, overlap, row_number() OVER(ORDER BY reservation DESC)-1 AS newer
       FROM pandascore_request WHERE requested_at>now()-interval '1 hour') windowed`

var pandaScoreAccountLock = common.AdvisoryLockKey("pandascore-budget:account")

type PandaScoreBudget struct {
	pool *pgxpool.Pool
}

func NewPandaScoreBudget(pool *pgxpool.Pool) *PandaScoreBudget {
	return &PandaScoreBudget{pool: pool}
}

func (b *PandaScoreBudget) Reserve(ctx context.Context, tokenHash string, deadlineCheck bool) (bool, error) {
	return b.ReserveResource(ctx, tokenHash, "", "", deadlineCheck)
}

func (b *PandaScoreBudget) ReserveResource(ctx context.Context, tokenHash, resourceKey, routeKey string, deadlineCheck bool) (bool, error) {
	ticket, err := b.ReserveRequest(ctx, tokenHash, resourceKey, routeKey, deadlineCheck)
	return ticket != 0, err
}

// One installation shares the account window across roles and key rotations.
func (b *PandaScoreBudget) ReserveRequest(ctx context.Context, tokenHash, resourceKey, routeKey string, deadlineCheck bool) (int64, error) {
	// Commit separately from business work: a failed sync still spent its request.
	tx, err := b.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", pandaScoreAccountLock); err != nil {
		return 0, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pandascore_request WHERE requested_at <= $1`, now.Add(-time.Hour)); err != nil {
		return 0, err
	}

	var total, regular, outstanding int
	var blocked, observed bool
	var remaining int
	if err := tx.QueryRow(ctx, `SELECT regular+urgent, regular, outstanding,
        EXISTS(SELECT 1 FROM pandascore_cooldown WHERE token_hash IN ($1,$3,$4,'account') AND until_at>$2),
        available IS NOT NULL,COALESCE(available,900) FROM (`+pandaScoreWindow+`) budget`, tokenHash, now, resourceKey, routeKey).Scan(&total, &regular, &outstanding, &blocked, &observed, &remaining); err != nil {
		return 0, err
	}
	// Optional map pages yield to regular result checks and the deadline reserve.
	if routeKey != "" && (!observed || regular >= liveRefreshCutoff || remaining <= 900-liveRefreshCutoff-(total-regular)) {
		return 0, tx.Commit(ctx)
	}
	if blocked || !pandaScoreAllowed(total, regular, remaining, deadlineCheck) {
		return 0, tx.Commit(ctx)
	}
	// Keep daily totals after the account window expires.
	var ticket int64
	if err := tx.QueryRow(ctx, `WITH reserved AS (
    INSERT INTO pandascore_request(token_hash, requested_at, deadline_check, outstanding, overlap) VALUES ($1,$2,$3,true,$4)
    RETURNING requested_at, deadline_check,reservation
 ), charged AS (
 INSERT INTO provider_request_budget(provider, day, attempts)
 SELECT CASE WHEN deadline_check THEN 'PANDASCORE_DEADLINE' ELSE 'PANDASCORE_REGULAR' END,
        (requested_at AT TIME ZONE 'UTC')::date, 1 FROM reserved
 ON CONFLICT(provider, day) DO UPDATE SET attempts=provider_request_budget.attempts+1) SELECT reservation FROM reserved`, tokenHash, now, deadlineCheck, outstanding).Scan(&ticket); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return ticket, nil
}

func pandaScoreAllowed(total, regular, remaining int, deadlineCheck bool) bool {
	if remaining <= 0 || total >= 900 {
		return false
	}
	deadlineReserve := 100 - (total - regular)
	if deadlineCheck {
		return deadlineReserve > 0
	}
	return regular < 800 && remaining > deadlineReserve
}

func (b *PandaScoreBudget) ObserveRemaining(ctx context.Context, ticket int64, remaining int) error {
	_, err := b.pool.Exec(ctx, `UPDATE pandascore_request SET outstanding=false, remaining=least(remaining,NULLIF($2::integer,0))
 FROM (SELECT pg_advisory_xact_lock($3)) guard WHERE reservation=$1`, ticket, remaining, pandaScoreAccountLock)
	return err
}

func (b *PandaScoreBudget) Cooldown(ctx context.Context, tokenHash string, until time.Time) error {
	_, err := b.pool.Exec(ctx, `INSERT INTO pandascore_cooldown SELECT $1,$2 FROM (SELECT pg_advisory_xact_lock($3)) guard
		ON CONFLICT (token_hash) DO UPDATE SET until_at=GREATEST(pandascore_cooldown.until_at,excluded.until_at)`, tokenHash, until, pandaScoreAccountLock)
	if err != nil {
		return fmt.Errorf("save PandaScore cooldown: %w", err)
	}
	return nil
}
