package postgres

import (
	"context"
	"cybersport-predictor/internal/domain/enrichment"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"time"
)

func (r *EnrichmentRepository) RecordRankingChannel(ctx context.Context, source enrichment.Source, channel string, published *time.Time, detail string) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO ranking_channel_state(source,channel,last_success_at,last_error_at,last_error,consecutive_failures,published_at)
 VALUES($1,$2,CASE WHEN $4='' THEN now() END,CASE WHEN $4<>'' THEN now() END,$4,CASE WHEN $4='' THEN 0 ELSE 1 END,CASE WHEN $4='' THEN $3::timestamptz END)
 ON CONFLICT(source,channel) DO UPDATE SET last_success_at=CASE WHEN $4='' THEN now() ELSE ranking_channel_state.last_success_at END,
 last_error_at=CASE WHEN $4<>'' THEN now() ELSE ranking_channel_state.last_error_at END,last_error=CASE WHEN $4<>'' THEN $4 ELSE ranking_channel_state.last_error END,
 consecutive_failures=CASE WHEN $4='' THEN 0 ELSE ranking_channel_state.consecutive_failures+1 END,
 published_at=GREATEST(CASE WHEN $4='' THEN excluded.published_at END,ranking_channel_state.published_at)`, source, channel, published, detail)
	return err
}
func (r *EnrichmentRepository) UseRankingChannel(ctx context.Context, source enrichment.Source, channel string, published *time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO ranking_source_channel(source,channel,applied_published_at)
 VALUES($1,$2,$3)
 ON CONFLICT(source) DO UPDATE SET channel=excluded.channel, applied_published_at=excluded.applied_published_at
 WHERE ranking_source_channel.applied_published_at IS NULL
    OR excluded.applied_published_at > ranking_source_channel.applied_published_at`, source, channel, published)
	return err
}

// RecoverHLTVPublication restores missing metadata from a recorded successful import.
func (r *EnrichmentRepository) RecoverHLTVPublication(ctx context.Context) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `
		UPDATE ranking_source_channel AS active
		   SET applied_published_at = fetched.published_at
		  FROM ranking_channel_state AS fetched
		  JOIN provider_sync_state AS applied ON applied.provider = fetched.source
		 WHERE active.source = 'HLTV' AND active.channel = 'APIFY'
		   AND active.applied_published_at IS NULL
		   AND fetched.source = active.source AND fetched.channel = active.channel
		   AND applied.last_success_at >= fetched.last_success_at
		   AND EXISTS (
		       SELECT 1 FROM team_ranking AS ranking
		        WHERE ranking.source = active.source AND ranking.published_at = fetched.published_at
		          AND ranking.fetched_at BETWEEN fetched.last_success_at AND applied.last_success_at
		   )
		   AND NOT EXISTS (
		       SELECT 1 FROM team_ranking AS ranking
		        WHERE ranking.source = active.source AND ranking.published_at > fetched.published_at
		   )`)
	return err
}

// ClaimRankingRefresh commits before provider calls so restarts share the same cadence.
func (r *EnrichmentRepository) ClaimRankingRefresh(ctx context.Context, job string) (int64, error) {
	var claim int64
	err := r.pool.QueryRow(ctx, `INSERT INTO ranking_refresh(job,revision,next_at) SELECT $1,1,statement_timestamp()+interval '5 minutes' WHERE NOT EXISTS(SELECT 1 FROM ranking_refresh WHERE job=$1 AND next_at>statement_timestamp())
 ON CONFLICT(job) DO UPDATE SET revision=ranking_refresh.revision+1,next_at=excluded.next_at WHERE ranking_refresh.next_at<=statement_timestamp()
 RETURNING revision`, job).Scan(&claim)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return claim, err
}

func (r *EnrichmentRepository) FinishRankingRefresh(ctx context.Context, job string, claim int64, interval time.Duration) error {
	tag, err := r.pool.Exec(ctx, `UPDATE ranking_refresh SET next_at=statement_timestamp()+$3::interval WHERE job=$1 AND revision=$2`, job, claim, interval)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("ranking refresh superseded")
	}
	return err
}
