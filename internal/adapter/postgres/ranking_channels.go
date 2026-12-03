package postgres

import (
	"context"
	"cs2predictor/internal/domain/enrichment"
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

func (r *EnrichmentRepository) RankingChannels(ctx context.Context, source enrichment.Source) ([]enrichment.RankingChannel, string, *time.Time, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT c.channel,c.last_success_at,c.last_error_at,c.last_error,c.consecutive_failures,c.published_at,COALESCE(s.channel,''),s.applied_published_at FROM ranking_channel_state c LEFT JOIN ranking_source_channel s USING(source) WHERE c.source=$1 ORDER BY c.channel`, source)
	if err != nil {
		return nil, "", nil, err
	}
	defer rows.Close()
	out := []enrichment.RankingChannel{}
	var active string
	var applied *time.Time
	for rows.Next() {
		var c enrichment.RankingChannel
		if err := rows.Scan(&c.Channel, &c.LastSuccessAt, &c.LastErrorAt, &c.LastError, &c.Failures, &c.PublishedAt, &active, &applied); err != nil {
			return nil, "", nil, err
		}
		out = append(out, c)
	}
	return out, active, applied, rows.Err()
}
