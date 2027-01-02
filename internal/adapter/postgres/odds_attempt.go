package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/platform/common"
)

func (r *OddsRepository) RecordOddsAttempt(ctx context.Context, match common.MatchID, window int, reason string, at time.Time) error {
	source := "scoring:"
	if r.preview {
		source = "market:"
	}
	throttled := reason == "quota_exhausted" || reason == "provider_deferred"
	_, err := executor(ctx, r.pool).Exec(ctx,
		"INSERT INTO match_odds_attempt(match_id,search_window,bucket_at,reason,last_at) VALUES($1,$2,$3,$4,$5) ON CONFLICT(match_id,search_window,bucket_at,reason) DO UPDATE SET attempts=match_odds_attempt.attempts+1,last_at=GREATEST(match_odds_attempt.last_at,excluded.last_at) WHERE NOT $6",
		match.Value, window, at.Truncate(15*time.Minute), source+reason, at, throttled)
	return err
}
