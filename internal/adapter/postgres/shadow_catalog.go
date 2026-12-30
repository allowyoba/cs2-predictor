package postgres

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/adapter/shadow"
	"cybersport-predictor/internal/platform/quota"
	"github.com/jackc/pgx/v5"
)

func (r *OddsRepository) ShadowTargets(ctx context.Context, now time.Time, source string) ([]shadow.Target, error) {
	rows, err := r.pool.Query(ctx, marketAudience+`
 SELECT i.id,i.team_a,i.team_b,a.name,b.name,lower(g.code::text),i.series_kind::text,i.series_size,i.scheduled_at,last.observed_at,last.winner_lines
 FROM (SELECT DISTINCT id,team_a,team_b,game_id,series_kind,series_size,scheduled_at FROM interested) i
 LEFT JOIN LATERAL (
 SELECT observed_at,winner_lines FROM shadow_catalog_observation o
 WHERE $2::text='ODDSLINK' AND o.provider=$2 AND o.match_id=i.id
 AND o.scheduled_at=i.scheduled_at AND o.series_kind=i.series_kind::text AND o.series_size=i.series_size
 AND o.team_a=i.team_a AND o.team_b=i.team_b AND o.observed_at<=$1
 ORDER BY o.observed_at DESC LIMIT 1
 ) last ON true JOIN team a ON a.id=i.team_a JOIN team b ON b.id=i.team_b
 JOIN game g ON g.id=i.game_id WHERE i.scheduled_at>$1::timestamptz+interval '1 minute'
 ORDER BY i.scheduled_at,i.id`, now, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []shadow.Target
	for rows.Next() {
		var t shadow.Target
		var observed *time.Time
		if err := rows.Scan(&t.ID.Value, &t.A.Value, &t.B.Value, &t.Home, &t.Away, &t.Game, &t.Kind, &t.Size, &t.Start, &observed, &t.Lines); err != nil {
			return nil, err
		}
		if observed != nil {
			t.Observed = *observed
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *OddsRepository) ShadowAccount(ctx context.Context, provider string) (quota.Allowance, error) {
	var a quota.Allowance
	err := r.pool.QueryRow(ctx, `SELECT observed_at,reset_at,remaining,bytes_remaining FROM shadow_account
 WHERE provider=$1 AND reset_at>now() AND observed_at<=now() AND (observed_at>=now()-interval '24 hours' OR remaining=0)`, provider).Scan(&a.ObservedAt, &a.ResetAt, &a.Remaining, &a.BytesRemaining)
	if errors.Is(err, pgx.ErrNoRows) {
		return quota.Allowance{}, nil
	}
	return a, err
}

func (r *OddsRepository) RecordShadowCatalog(ctx context.Context, provider string, t shadow.Target, observed time.Time, outcome string) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO shadow_catalog_observation(provider,match_id,team_a,team_b,scheduled_at,series_kind,series_size,observed_at,outcome,winner_lines)
 SELECT $1,m.id,$3,$4,m.scheduled_at,m.series_kind::text,m.series_size,$8,$9,$10::jsonb
 FROM esport_match m JOIN match_team a ON a.match_id=m.id AND a.position=1
 JOIN match_team b ON b.match_id=m.id AND b.position=2
 WHERE m.id=$2 AND a.team_id=$3 AND b.team_id=$4 AND m.scheduled_at=$5 AND m.series_kind::text=$6
 AND m.series_size=$7 AND m.status='NOT_STARTED' AND m.scheduled_at>clock_timestamp() AND m.scheduled_at>$8
 ON CONFLICT DO NOTHING`, provider, t.ID.Value, t.A.Value, t.B.Value, t.Start, t.Kind, t.Size, observed, outcome, t.Lines)
	return err
}

func (r *OddsRepository) SaveLinkAllowance(ctx context.Context, a quota.Allowance) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO shadow_account(provider,observed_at,reset_at,remaining)
 VALUES('ODDSLINK',$1,$2,$3)
 ON CONFLICT(provider) DO UPDATE SET observed_at=excluded.observed_at,reset_at=excluded.reset_at,remaining=excluded.remaining
 WHERE shadow_account.observed_at<excluded.observed_at`, a.ObservedAt, a.ResetAt, a.Remaining)
	return err
}
