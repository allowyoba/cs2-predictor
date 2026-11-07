package postgres

import (
	"context"
	"errors"

	"cs2predictor/internal/platform/matchcard"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type RenderedCards struct{ pool *pgxpool.Pool }

func NewRenderedCards(pool *pgxpool.Pool) *RenderedCards { return &RenderedCards{pool: pool} }

func (r *RenderedCards) LoadOrRender(ctx context.Context, key string, render func() (matchcard.Media, error)) (matchcard.Media, error) {
	var media matchcard.Media
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		db := executor(ctx, r.pool)
		// Serialize the same artwork across requests and replicas.
		if _, err := db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 82))`, key); err != nil {
			return err
		}
		err := db.QueryRow(ctx, `SELECT data,mime,filename FROM rendered_card WHERE cache_key=$1`, key).Scan(&media.Data, &media.MIME, &media.Filename)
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
