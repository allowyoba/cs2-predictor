package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"cs2predictor/internal/platform/common"
)

// RetentionRepository trims transient records while retaining payment receipts.
type RetentionRepository struct {
	pool *pgxpool.Pool
}

func NewRetentionRepository(pool *pgxpool.Pool) *RetentionRepository {
	return &RetentionRepository{pool: pool}
}

var _ common.RetentionRepository = (*RetentionRepository)(nil)

// DeleteProcessedUpdatesBefore drops dedup rows old enough that Telegram
// will never retry the update they guard. Telegram gives up re-delivering a
// webhook long before this, so an entry older than the cutoff can no longer
// suppress anything.
func (r *RetentionRepository) DeleteProcessedUpdatesBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx,
		`DELETE FROM processed_telegram_update WHERE processed_at < $1 AND (lease_until IS NULL OR lease_until <= now())`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DeletePublishedOutboxBefore drops outbox rows that were successfully
// published before the cutoff. Unpublished rows are never touched, however
// old: those are still owed to somebody.
func (r *RetentionRepository) DeletePublishedOutboxBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx,
		`DELETE FROM outbox_event WHERE coalesce(published_at, discarded_at) < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DeleteResolvedUnsubscribesBefore drops approval requests that were
// already confirmed or rejected. Unresolved ones stay: they're read back
// (and rejected on expiry) by the domain's own Expired check, which is what
// makes a stale button fail closed rather than silently execute.
func (r *RetentionRepository) DeleteResolvedUnsubscribesBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx,
		`DELETE FROM pending_approval WHERE resolved_at IS NOT NULL AND resolved_at < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DeleteProcessedUpdatesExceeding keeps at most maxRows of the newest dedup
// rows — the row-count backstop under DeleteProcessedUpdatesBefore's TTL
// (see RetentionRepository's doc comment). Finding the maxRows-th newest
// row's timestamp and deleting everything strictly older reuses the same
// indexed-by-processed_at delete DeleteProcessedUpdatesBefore already does,
// rather than a separate deletion strategy; the OFFSET subquery costs one
// index-ordered scan capped at maxRows rows, not a scan of the table.
func (r *RetentionRepository) DeleteProcessedUpdatesExceeding(ctx context.Context, maxRows int) (int64, error) {
	if maxRows <= 0 {
		return 0, nil
	}
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		DELETE FROM processed_telegram_update
		 WHERE (lease_until IS NULL OR lease_until <= now()) AND processed_at < COALESCE(
		   (SELECT processed_at FROM processed_telegram_update ORDER BY processed_at DESC OFFSET ($1 - 1) LIMIT 1),
		   '-infinity'::timestamptz)`, maxRows)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DeletePublishedOutboxExceeding is DeleteProcessedUpdatesExceeding's sibling
// for published outbox rows — unpublished rows are never touched, same as
// DeletePublishedOutboxBefore.
func (r *RetentionRepository) DeletePublishedOutboxExceeding(ctx context.Context, maxRows int) (int64, error) {
	if maxRows <= 0 {
		return 0, nil
	}
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		DELETE FROM outbox_event
		 WHERE coalesce(published_at, discarded_at) IS NOT NULL
		   AND coalesce(published_at, discarded_at) < COALESCE(
		     (SELECT coalesce(published_at, discarded_at) FROM outbox_event WHERE coalesce(published_at, discarded_at) IS NOT NULL ORDER BY coalesce(published_at, discarded_at) DESC OFFSET ($1 - 1) LIMIT 1),
		     '-infinity'::timestamptz)`, maxRows)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DeleteAdminActionsBefore trims the per-chat change history. Only the
// newest AdminActionHistorySize entries are ever displayed, so anything
// past the window is kept purely for a "what happened last month?"
// question, and eventually not even that.
func (r *RetentionRepository) DeleteAdminActionsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx,
		`DELETE FROM admin_action_log WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (r *RetentionRepository) DeleteUnpaidInvoicesBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, `DELETE FROM donation_invoice WHERE paid_at IS NULL AND created_at < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Keep current and previous UTC budget months; expired HTTP payloads are disposable.
func (r *RetentionRepository) DeleteExpiredProviderState(ctx context.Context, now time.Time) (int64, error) {
	var removed int64
	err := executor(ctx, r.pool).QueryRow(ctx, `WITH expired AS(DELETE FROM provider_http_cache WHERE expires_at<=$1 RETURNING 1),
 old_budget AS(DELETE FROM provider_request_budget WHERE day<(date_trunc('month',$1::timestamptz AT TIME ZONE 'UTC')-interval '1 month')::date RETURNING 1)
 SELECT (SELECT count(*) FROM expired)+(SELECT count(*) FROM old_budget)`, now).Scan(&removed)
	return removed, err
}

func (r *RetentionRepository) DeleteUnusedMedia(ctx context.Context) error {
	if err := NewRenderedCards(r.pool).DeleteUnused(ctx); err != nil {
		return err
	}
	_, err := executor(ctx, r.pool).Exec(ctx, `DELETE FROM telegram_media_file WHERE last_used_at<now()-interval '90 days'; DELETE FROM telegram_delivery_receipt r WHERE r.created_at<now()-interval '90 days'
		AND NOT EXISTS (
			SELECT 1 FROM outbox_event o
			WHERE o.published_at IS NULL AND o.discarded_at IS NULL
				AND o.aggregate_type='MATCH_POLL' AND o.event_type='telegram.match-result'
				AND o.id::text=r.delivery_key
		)`)
	return err
}

func (r *RetentionRepository) DeleteEarlyVotesBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		DELETE FROM early_telegram_vote v
		WHERE v.received_at < $1 AND NOT EXISTS (
			SELECT 1 FROM match_poll p WHERE p.telegram_poll_id=v.telegram_poll_id AND p.status='OPEN'
		)`, cutoff)
	return tag.RowsAffected(), err
}
