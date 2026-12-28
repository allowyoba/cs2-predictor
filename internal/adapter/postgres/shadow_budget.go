package postgres

import (
	"context"
	"time"

	"cs2predictor/internal/platform/quota"
)

// ReserveShadow commits independently. Unknown outcomes keep the full reservation.
func (r *OddsRepository) ReserveShadow(ctx context.Context, req quota.Request) (int64, error) {
	l, ok := quota.ShadowLimits(req.Provider)
	if !ok {
		return 0, nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", req.Provider); err != nil {
		return 0, err
	}
	var now time.Time
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return 0, err
	}
	now = now.UTC()
	if !req.Allowed(l, now) {
		return 0, nil
	}
	day := now.Truncate(24 * time.Hour)
	// A rolling 31 days also covers billing periods crossing calendar boundaries.
	month := day.AddDate(0, 0, -31)
	var allowed bool
	err = tx.QueryRow(ctx, `WITH recent AS (
 SELECT COALESCE(sum(units) FILTER(WHERE requested_at>$2::timestamptz-interval '60 seconds'),0) minute_used,
 COALESCE(sum(units) FILTER(WHERE requested_at>=$3),0) account_used,
 COALESCE(sum(compressed_bytes) FILTER(WHERE requested_at>=$3),0) account_bytes,
 COALESCE(sum(compressed_bytes) FILTER(WHERE requested_at>=$4),0) daily_bytes
 FROM shadow_request WHERE provider=$1 AND requested_at>=$2::timestamptz-interval '25 hours'
 ), totals AS (
 SELECT COALESCE(sum(attempts),0) monthly,COALESCE(sum(attempts) FILTER(WHERE day=$5),0) daily
 FROM provider_request_budget WHERE provider=$1 AND day>=$6
 )
 SELECT minute_used+$7<=$8 AND daily+$7<=$9 AND ($10::int=0 OR monthly+$7<=$10)
 AND account_used+$7<=$11
 AND ($12::bigint=0 OR (daily_bytes+$13<=$12 AND account_bytes+$13<=$14))
 AND NOT EXISTS(SELECT 1 FROM provider_retry_state WHERE provider=$1 AND retry_after>$2)
 FROM recent,totals`, req.Provider, now, req.Account.ObservedAt, day, day.Format("2006-01-02"), month.Format("2006-01-02"), req.Units, l.PerMinute, l.PerDay, l.PerMonth, req.Account.Remaining, l.BytesPerDay, req.MaxBytes, req.Account.BytesRemaining).Scan(&allowed)
	if err != nil || !allowed {
		return 0, err
	}
	var id int64
	err = tx.QueryRow(ctx, `WITH counted AS (
 INSERT INTO provider_request_budget(provider,day,attempts) VALUES($1,$2,$3)
 ON CONFLICT(provider,day) DO UPDATE SET attempts=provider_request_budget.attempts+excluded.attempts
 RETURNING provider)
 INSERT INTO shadow_request(provider,requested_at,units,compressed_bytes) SELECT provider,$4,$3,$5 FROM counted RETURNING id`, req.Provider, day.Format("2006-01-02"), req.Units, now, req.MaxBytes).Scan(&id)
	if err != nil {
		return 0, err
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	return id, nil
}

func (r *OddsRepository) FinishShadow(ctx context.Context, provider string, id, compressed int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE shadow_request SET compressed_bytes=$3,finished=true
 WHERE provider=$1 AND id=$2 AND NOT finished AND $3::bigint BETWEEN 0 AND compressed_bytes`, provider, id, compressed)
	return err
}
