package postgres

import (
	"context"
	"time"
)

func (r *CompetitionRepository) RecordProviderSuccess(ctx context.Context, provider string, at time.Time) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO competition_provider_success(provider,observed_at)
 VALUES(upper($1),$2) ON CONFLICT(provider) DO UPDATE SET observed_at=excluded.observed_at
 WHERE competition_provider_success.observed_at<excluded.observed_at`, provider, at)
	return err
}

func (r *CompetitionRepository) LastProviderSuccess(ctx context.Context, providers []string, since, now time.Time) (time.Time, error) {
	var at *time.Time
	err := r.pool.QueryRow(ctx, `SELECT max(observed_at) FROM competition_provider_success
 WHERE provider=ANY($1) AND observed_at BETWEEN $2 AND $3`, providers, since, now).Scan(&at)
	if err != nil || at == nil {
		return time.Time{}, err
	}
	return *at, nil
}
