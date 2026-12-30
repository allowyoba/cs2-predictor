package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/domain/prediction"
)

func (r *OddsRepository) OddsModelHistory(ctx context.Context, game competition.GameCode, from, until time.Time, includeMarket bool) ([]oddsmodel.Match, error) {
	return r.modelHistory(ctx, game, from, until, includeMarket, false)
}

// ObservedModelHistory excludes results with no recorded receipt time.
func (r *OddsRepository) ObservedModelHistory(ctx context.Context, game competition.GameCode, from, until time.Time, includeMarket bool) ([]oddsmodel.Match, error) {
	return r.modelHistory(ctx, game, from, until, includeMarket, true)
}

func (r *OddsRepository) modelHistory(ctx context.Context, game competition.GameCode, from, until time.Time, includeMarket, observedOnly bool) ([]oddsmodel.Match, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
SELECT m.id,t1.team_id,t2.team_id,COALESCE(m.actual_started_at,m.scheduled_at),availability.at,
       m.series_kind,m.series_size,m.first_score,m.second_score,
       COALESCE(ms.name,''),COALESCE(ms.first_score,0),COALESCE(ms.second_score,0),ms.observed_at,
       CASE WHEN historical.prices IS NOT NULL AND (legacy.at IS NULL OR historical.at>=legacy.at) THEN historical.prices ELSE legacy.prices END,
       CASE WHEN historical.prices IS NOT NULL AND (legacy.at IS NULL OR historical.at>=legacy.at) THEN historical.at ELSE legacy.at END
FROM esport_match m
JOIN tournament_event e ON e.id=m.event_id
JOIN game g ON g.id=e.game_id
JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1
JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
LEFT JOIN LATERAL (
    SELECT q.observed_at AS at, CASE WHEN q.first_team_id=t1.team_id THEN q.prices ELSE
       (SELECT jsonb_object_agg(split_part(key,':',2)||':'||split_part(key,':',1),value) FROM jsonb_each(q.prices)) END AS prices
    FROM match_market_quote_history q
    WHERE $5 AND q.bookmaker NOT LIKE $6 AND q.match_id=m.id AND q.series_kind=m.series_kind AND q.series_size=m.series_size
      AND q.observed_at<=COALESCE(m.actual_started_at,m.scheduled_at)-make_interval(secs => $4)
      AND ((q.first_team_id=t1.team_id AND q.second_team_id=t2.team_id) OR
           (q.first_team_id=t2.team_id AND q.second_team_id=t1.team_id))
    ORDER BY q.observed_at DESC, q.bookmaker, q.first_team_id LIMIT 1
) historical ON true
LEFT JOIN LATERAL (
    SELECT max(p.observed_at) AS at, jsonb_object_agg(
      CASE WHEN p.first_team_id=t1.team_id THEN opt.first_score::text||':'||opt.second_score::text
           ELSE opt.second_score::text||':'||opt.first_score::text END, price.price_cents) AS prices
    FROM (
        SELECT p.id,p.first_team_id,s.observed_at FROM match_poll p JOIN poll_odds_snapshot s ON s.poll_id=p.id
        WHERE $5 AND s.bookmaker NOT LIKE $6 AND p.match_id=m.id AND p.status <> 'CANCELLED' AND s.format_kind=m.series_kind AND s.format_size=m.series_size
          AND s.observed_at <= COALESCE(m.actual_started_at,m.scheduled_at)-make_interval(secs => $4)
          AND ((p.first_team_id=t1.team_id AND p.second_team_id=t2.team_id) OR
               (p.first_team_id=t2.team_id AND p.second_team_id=t1.team_id))
        ORDER BY s.observed_at DESC,p.id LIMIT 1
    ) p JOIN poll_option opt ON opt.poll_id=p.id
        JOIN poll_option_odds price ON price.poll_id=opt.poll_id AND price.option_index=opt.option_index
) legacy ON true
LEFT JOIN LATERAL (
    SELECT GREATEST(m.result_observed_at, CASE WHEN $7 THEN
      (SELECT o.observed_at FROM match_result_observation o WHERE o.match_id=m.id ORDER BY revision DESC LIMIT 1)
      END, COALESCE(m.finished_at, (SELECT min(s.settled_at) FROM match_poll p
      JOIN match_settlement s ON s.poll_id=p.id WHERE p.match_id=m.id))) AS at
) availability ON true
LEFT JOIN match_map_score ms ON ms.match_id=m.id AND g.code='CS2'
 AND (NOT $7 OR (ms.observed_at IS NOT NULL AND ms.observed_at<$3))
WHERE g.code=$1 AND (NOT $7 OR m.result_observed_at IS NOT NULL) AND m.status='FINISHED' AND m.first_score IS NOT NULL
  AND availability.at>COALESCE(m.actual_started_at,m.scheduled_at)
  AND COALESCE(m.actual_started_at,m.scheduled_at)>=$2 AND availability.at<$3
ORDER BY availability.at,m.id,ms.position`,
		game, from, until, oddsmodel.PrematchHorizon.Seconds(), includeMarket, prediction.InternalOddsSourcePrefix+"%", observedOnly)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []oddsmodel.Match
	for rows.Next() {
		var match oddsmodel.Match
		var name string
		var score competition.MatchScore
		var marketAt, mapAt *time.Time
		if err := rows.Scan(&match.ID.Value, &match.First.Value, &match.Second.Value, &match.StartedAt, &match.AvailableAt, &match.Format.Kind,
			&match.Format.Size, &match.Final.First, &match.Final.Second, &name, &score.First, &score.Second, &mapAt, &match.MarketPrices, &marketAt); err != nil {
			return nil, err
		}
		if len(history) == 0 || history[len(history)-1].ID != match.ID {
			if marketAt != nil {
				match.MarketObservedAt = *marketAt
			}
			history = append(history, match)
		}
		if score.First != score.Second {
			current := &history[len(history)-1]
			played := oddsmodel.Map{Name: name, Winner: score.Outcome(), AvailableAt: current.AvailableAt}
			if mapAt != nil && mapAt.After(played.AvailableAt) {
				played.AvailableAt = *mapAt
			}
			current.Maps = append(current.Maps, played)
		}
	}
	return history, rows.Err()
}
