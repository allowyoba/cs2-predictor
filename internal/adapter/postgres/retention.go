package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/platform/common"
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
		`WITH expired_interactions AS (
 DELETE FROM telegram_interaction WHERE full_at<now()-interval '10 minutes'
 ), old_receipts AS (
 DELETE FROM telegram_vote_receipt r WHERE r.received_at<$1
 AND NOT EXISTS (SELECT FROM early_telegram_vote v WHERE v.update_id=r.update_id)
 ), expired_attempts AS (
 DELETE FROM match_poll_attempt a WHERE a.attempted_at<$1
 AND NOT EXISTS (SELECT FROM match_poll p WHERE p.id=a.poll_id AND p.status='OPEN')
 ) DELETE FROM processed_telegram_update WHERE processed_at < $1 AND (lease_until IS NULL OR lease_until <= now()) AND NOT EXISTS (SELECT FROM telegram_odds_vote_inbox i WHERE i.update_id=processed_telegram_update.update_id)`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Keep only the verified poll binding and queue time on the existing receipt.
const preserveResultLatency = `
 RETURNING id,occurred_at,aggregate_type,aggregate_id,event_type,published_at,discarded_at,
           payload->>'chatId' AS chat,payload->>'replyToMessageId' AS reply
), linked AS (
 UPDATE telegram_delivery_receipt d SET result_poll_id=p.id,result_queued_at=o.occurred_at
 FROM removed o JOIN match_poll p ON p.id::text=o.aggregate_id AND p.chat_id::text=o.chat
   AND p.telegram_message_id::text=o.reply
 WHERE o.event_type='telegram.match-result' AND o.aggregate_type='MATCH_POLL'
   AND o.published_at IS NOT NULL AND o.discarded_at IS NULL
   AND o.occurred_at>=now()-interval '30 days' AND d.delivery_key=o.id::text
   AND d.created_at BETWEEN o.occurred_at AND now() AND d.result_poll_id IS NULL
)
SELECT count(*) FROM removed`

// DeletePublishedOutboxBefore drops outbox rows that were successfully
// published before the cutoff. Unpublished rows are never touched, however
// old: those are still owed to somebody.
func (r *RetentionRepository) DeletePublishedOutboxBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	var deleted int64
	err := executor(ctx, r.pool).QueryRow(ctx, `WITH removed AS (
 DELETE FROM outbox_event WHERE coalesce(published_at, discarded_at) < $1`+preserveResultLatency, cutoff).Scan(&deleted)
	return deleted, err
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

// DeleteProcessedUpdatesExceeding caps completed updates and leaves recovery rows to the time-based sweep.
func (r *RetentionRepository) DeleteProcessedUpdatesExceeding(ctx context.Context, maxRows int) (int64, error) {
	if maxRows <= 0 {
		return 0, nil
	}
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		DELETE FROM processed_telegram_update
		 WHERE lease_until IS NULL AND NOT EXISTS (SELECT FROM telegram_odds_vote_inbox i WHERE i.update_id=processed_telegram_update.update_id)
		   AND (processed_at, update_id) < (
		     SELECT processed_at, update_id FROM processed_telegram_update
		     WHERE lease_until IS NULL
		     ORDER BY processed_at DESC, update_id DESC OFFSET ($1 - 1) LIMIT 1)`, maxRows)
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
	var deleted int64
	err := executor(ctx, r.pool).QueryRow(ctx, `WITH removed AS (
 DELETE FROM outbox_event
		 WHERE coalesce(published_at, discarded_at) IS NOT NULL
		   AND (coalesce(published_at, discarded_at), occurred_at, id) < (
		     SELECT coalesce(published_at, discarded_at), occurred_at, id FROM outbox_event
		     WHERE coalesce(published_at, discarded_at) IS NOT NULL
		     ORDER BY coalesce(published_at, discarded_at) DESC, occurred_at DESC, id DESC
		     OFFSET ($1 - 1) LIMIT 1)`+preserveResultLatency, maxRows).Scan(&deleted)
	return deleted, err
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
 paused AS(DELETE FROM pandascore_cooldown WHERE until_at<=$1 RETURNING 1),
 stale_refresh AS(
 DELETE FROM cs2_map_refresh WHERE match_id IN (
 SELECT match_id FROM cs2_map_refresh WHERE claimed_at<$1::timestamptz-interval '7 days' AND next_at<=$1
 ORDER BY claimed_at LIMIT 500 FOR UPDATE SKIP LOCKED
 ) RETURNING 1),
 old_budget AS(DELETE FROM provider_request_budget WHERE day<(date_trunc('month',$1::timestamptz AT TIME ZONE 'UTC')-interval '1 month')::date RETURNING 1)
 SELECT (SELECT count(*) FROM expired)+(SELECT count(*) FROM old_budget)+(SELECT count(*) FROM paused)+(SELECT count(*) FROM stale_refresh)`, now).Scan(&removed)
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
				AND o.id::text=r.delivery_key
		)`)
	return err
}

func (r *RetentionRepository) DeleteEarlyVotesBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		DELETE FROM early_telegram_vote v
		WHERE v.received_at < $1 AND NOT EXISTS (
			SELECT 1 FROM match_poll p WHERE p.telegram_poll_id=v.telegram_poll_id AND p.status IN ('OPEN','CLOSED')
        ) AND NOT EXISTS (
            SELECT FROM match_poll_attempt a JOIN match_poll p ON p.id=a.poll_id
            WHERE a.telegram_poll_id=v.telegram_poll_id AND a.publication IS NOT NULL
              AND p.status='OPEN' AND p.closes_at>statement_timestamp()
		)`, cutoff)
	return tag.RowsAffected(), err
}
