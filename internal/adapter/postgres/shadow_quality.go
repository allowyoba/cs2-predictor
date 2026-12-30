package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
)

// The first eligible publication fixes the baseline for both comparisons.
const pairedWinnerObservations = `WITH frozen AS (
 SELECT DISTINCT ON (m.id) m.id,m.scheduled_at,m.series_kind,m.series_size,m.first_score,m.second_score,
 g.code game,p.published_at,p.first_team_id,p.second_team_id,s.snapshot,
 LEAST(m.scheduled_at,m.actual_started_at) AS deadline
 FROM esport_match m JOIN tournament_event e ON e.id=m.event_id JOIN game g ON g.id=e.game_id
 JOIN match_poll p ON p.match_id=m.id AND p.status='CLOSED' AND p.closes_at=m.scheduled_at
 JOIN match_settlement ms ON ms.poll_id=p.id AND NOT ms.needs_vote_recount
 JOIN poll_odds_policy pol ON pol.poll_id=p.id AND pol.mode='INSTANT' AND pol.state='READY'
 JOIN poll_odds_snapshot os ON os.poll_id=p.id AND os.format_kind=m.series_kind AND os.format_size=m.series_size
 JOIN poll_internal_odds_snapshot s ON s.poll_id=p.id
 JOIN match_team a ON a.match_id=m.id AND a.position=1 AND a.team_id=p.first_team_id
 JOIN match_team b ON b.match_id=m.id AND b.position=2 AND b.team_id=p.second_team_id
 WHERE m.status='FINISHED' AND m.actual_started_at>=$1 AND m.actual_started_at<$2
 AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL
 AND p.telegram_poll_id<>'' AND p.telegram_message_id>0
 AND (s.snapshot->>'trained_before')::timestamptz=os.trained_before AND os.trained_before<=os.observed_at AND os.observed_at<=p.published_at
 AND s.recorded_at<=p.published_at AND ` + completePricedOptions + `
 AND p.published_at>=p.created_at AND p.published_at<LEAST(m.scheduled_at,m.actual_started_at)
 AND os.bookmaker='internal:'||(s.snapshot->>'version') AND os.fixture_id=m.id::text
 ORDER BY m.id,p.published_at,p.id
)
SELECT f.game,f.series_kind,f.series_size,f.first_score,f.second_score,f.snapshot,w.label,w.cutoff,
 coalesce((SELECT jsonb_agg(line) FROM shadow_catalog_observation o
 CROSS JOIN LATERAL jsonb_array_elements(NULLIF(o.winner_lines,'null'::jsonb)) line
 WHERE o.match_id=f.id AND o.outcome='matched' AND o.scheduled_at=f.scheduled_at
 AND o.team_a=f.first_team_id AND o.team_b=f.second_team_id
 AND o.series_kind=f.series_kind::text AND o.series_size=f.series_size
 AND o.observed_at BETWEEN w.cutoff-interval '30 minutes' AND w.cutoff),'[]'::jsonb)
FROM frozen f CROSS JOIN LATERAL (VALUES ('publication',f.published_at),('T-15',f.scheduled_at-interval '15 minutes')) w(label,cutoff)
WHERE w.cutoff>=f.published_at AND w.cutoff<f.deadline ORDER BY f.id,w.label`

type LossTotals struct{ LogLoss, Brier float64 }
type ShadowComparison struct {
	Eligible, Paired          int
	Model, Market25, Market50 *LossTotals
}

func (r *OddsRepository) ShadowQuality(ctx context.Context, from, until time.Time) (map[string]*ShadowComparison, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, pairedWinnerObservations, from, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]*ShadowComparison{}
	for rows.Next() {
		var game, window string
		var format competition.SeriesFormat
		var score competition.MatchScore
		var snapshot oddsmodel.Snapshot
		var at time.Time
		var lines []oddsmodel.WinnerLine
		if err := rows.Scan(&game, &format.Kind, &format.Size, &score.First, &score.Second, &snapshot, &window, &at, &lines); err != nil {
			return nil, err
		}
		if snapshot.TrainedBefore.IsZero() || snapshot.TrainedBefore.After(at) || !format.IsFinalScore(score) {
			continue
		}
		key := game + "/" + snapshot.Version + "/" + window
		if result[key] == nil {
			result[key] = &ShadowComparison{}
		}
		result[key].compare(format, score, snapshot, lines, at)
	}
	for _, group := range result {
		group.average()
	}
	return result, rows.Err()
}

func (s *ShadowComparison) compare(format competition.SeriesFormat, score competition.MatchScore, model oddsmodel.Snapshot, lines []oddsmodel.WinnerLine, at time.Time) {
	_, base := oddsmodel.EvaluateSnapshot(format, score, model.Probabilities)
	if base == nil {
		return
	}
	s.Eligible++
	market, n := oddsmodel.WinnerConsensus(lines, at, format.Kind == competition.FixedMaps && format.Size == 2)
	if n == 0 {
		return
	}
	_, a := oddsmodel.EvaluateSnapshot(format, score, oddsmodel.ShadowBlend(format, model.Probabilities, market, 0.25))
	_, b := oddsmodel.EvaluateSnapshot(format, score, oddsmodel.ShadowBlend(format, model.Probabilities, market, 0.50))
	if a == nil || b == nil {
		return
	}
	if s.Paired == 0 {
		s.Model, s.Market25, s.Market50 = &LossTotals{}, &LossTotals{}, &LossTotals{}
	}
	s.Paired++
	for target, loss := range map[*LossTotals]*oddsmodel.ForecastLoss{s.Model: base, s.Market25: a, s.Market50: b} {
		target.LogLoss += loss.LogLoss
		target.Brier += loss.Brier
	}
}

func (s *ShadowComparison) average() {
	if s.Paired == 0 {
		return
	}
	for _, loss := range []*LossTotals{s.Model, s.Market25, s.Market50} {
		loss.LogLoss /= float64(s.Paired)
		loss.Brier /= float64(s.Paired)
	}
}
