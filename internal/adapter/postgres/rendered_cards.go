package postgres

import (
	"context"
	"errors"

	"cybersport-predictor/internal/platform/matchcard"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type RenderedCards struct{ pool *pgxpool.Pool }

func NewRenderedCards(pool *pgxpool.Pool) *RenderedCards { return &RenderedCards{pool: pool} }

func (r *RenderedCards) LoadOrRender(ctx context.Context, key string, render func() (matchcard.Media, error)) (matchcard.Media, error) {
	var media matchcard.Media
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT data, mime, filename FROM rendered_card
		WHERE cache_key=$1 AND last_used_at >= now() - interval '1 hour'`, key).
		Scan(&media.Data, &media.MIME, &media.Filename)
	if !errors.Is(err, pgx.ErrNoRows) {
		return media, err
	}
	err = RunInTx(ctx, r.pool, func(ctx context.Context) error {
		db := executor(ctx, r.pool)
		// Serialize the same artwork across requests and replicas.
		if _, err := db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 82))`, key); err != nil {
			return err
		}
		err := db.QueryRow(ctx, `
			WITH touched AS (
				UPDATE rendered_card SET last_used_at=now()
				WHERE cache_key=$1 AND last_used_at < now() - interval '1 hour'
				RETURNING data, mime, filename
			)
			SELECT data, mime, filename FROM touched
			UNION ALL
			SELECT data, mime, filename FROM rendered_card
			WHERE cache_key=$1 AND NOT EXISTS (SELECT 1 FROM touched)`, key).Scan(&media.Data, &media.MIME, &media.Filename)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		media, err = render()
		if err != nil {
			return err
		}
		_, err = db.Exec(ctx, `INSERT INTO rendered_card(cache_key,data,mime,filename) VALUES($1,$2,$3,$4)`, key, media.Data, media.MIME, media.Filename)
		return err
	})
	return media, err
}

func (r *RenderedCards) DeleteUnused(ctx context.Context) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		if _, err := executor(ctx, r.pool).Exec(ctx, `DELETE FROM rendered_card WHERE cache_key IN (SELECT cache_key FROM rendered_card WHERE last_used_at<now()-interval '90 days' LIMIT 500)`); err != nil {
			return err
		}
		_, err := executor(ctx, r.pool).Exec(ctx, `DELETE FROM rendered_card WHERE cache_key IN (SELECT cache_key FROM (SELECT cache_key,sum(octet_length(data)) OVER(ORDER BY last_used_at DESC,cache_key) bytes FROM rendered_card) sizes WHERE bytes>536870912 LIMIT 500)`)
		return err
	})
}
