package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type MapRefresh struct {
	Store interface {
		ClaimMapRefresh(context.Context, time.Duration) (*competition.Match, uuid.UUID, error)
		FinishMapRefresh(context.Context, common.MatchID, uuid.UUID, []competition.MapScore) error
	}
	Provider interface {
		MapScores(context.Context, competition.Match) ([]competition.MapScore, error)
	}
	Window  time.Duration
	Lock    common.ClusterLock
	Metrics ProviderMetrics
	Log     *slog.Logger
}

func (j *MapRefresh) Dispatch(ctx context.Context) {
	_, err := j.Lock.Execute(ctx, "cs2predictor:cs2-map-refresh", j.refresh)
	if err != nil && !errors.Is(err, competition.ErrProviderQuota) {
		j.Log.Warn("optional CS2 map refresh failed", "reason", common.OperationalFailure(err))
	}
}

func (j *MapRefresh) refresh(ctx context.Context) error {
	window := j.Window
	if window <= 0 {
		window = 48 * time.Hour
	}
	match, token, err := j.Store.ClaimMapRefresh(ctx, window)
	if err != nil || match == nil {
		return err
	}
	start := time.Now()
	work, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	maps, err := j.Provider.MapScores(work, *match)
	outcome := "success"
	switch {
	case errors.Is(err, competition.ErrProviderQuota):
		outcome = "quota"
	case err != nil:
		outcome = "error"
	case len(maps) == 0:
		outcome = "incomplete"
	}
	if j.Metrics != nil {
		j.Metrics.RecordCall("PANDASCORE", "cs2_maps", outcome, time.Since(start))
	}
	if err != nil {
		return err
	}
	return j.Store.FinishMapRefresh(ctx, match.ID, token, maps)
}
