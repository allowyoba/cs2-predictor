package postgres

import (
	"context"
	"strconv"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

// Only the numeric ranks from archived AI inputs are used. A forecast's
// recording time is a conservative upper bound on when they were available.
const archivedRanks = `
 SELECT t.id, r->>'Source', f.predicted_at, r->>'PublishedAt', r->>'GlobalRank'
 FROM ai_prediction f JOIN esport_match m ON m.id=f.match_id
 JOIN tournament_event e ON e.id=m.event_id JOIN game g ON g.id=e.game_id
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(f.context#>'{context,rankings}')='array'
    THEN f.context#>'{context,rankings}' ELSE '[]'::jsonb END) r
 JOIN team t ON t.id IN (f.first_team_id,f.second_team_id) AND t.id::text=r#>>'{TeamID,Value}'
 WHERE g.code=$1 AND f.predicted_at>=$2 AND f.predicted_at<$3 AND f.predicted_at<COALESCE(m.actual_started_at,m.scheduled_at)
 AND r->>'Source' IS NOT NULL AND r->>'PublishedAt' IS NOT NULL AND r->>'GlobalRank' IS NOT NULL`

func (r *OddsRepository) PrematchEvidence(ctx context.Context, game competition.GameCode, from, until time.Time) (oddsmodel.PrematchEvidence, error) {
	out := oddsmodel.PrematchEvidence{Ranks: make(map[common.TeamID][]oddsmodel.RankObservation), Venues: make(map[common.MatchID][]oddsmodel.VenueObservation)}
	batch := &pgx.Batch{}
	since := from.AddDate(0, 0, -31)
	batch.Queue(archivedRanks, game, since, until).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var team common.TeamID
			var obs oddsmodel.RankObservation
			var stamp, rank string
			if err := rows.Scan(&team.Value, &obs.Source, &obs.Observed, &stamp, &rank); err != nil {
				return err
			}
			var err error
			if obs.Published, err = time.Parse(time.RFC3339Nano, stamp); err != nil || obs.Published.IsZero() || obs.Published.After(obs.Observed) {
				continue
			}
			if obs.Rank, err = strconv.Atoi(rank); err != nil || obs.Rank < 1 {
				continue
			}
			out.Ranks[team] = append(out.Ranks[team], obs)
		}
		return rows.Err()
	})
	batch.Queue(`SELECT o.team_id,o.source,o.observed_at,o.published_at,COALESCE(o.global_rank,0)
 FROM team_rank_observation o JOIN team t ON t.id=o.team_id JOIN game g ON g.id=t.game_id
 WHERE g.code=$1 AND o.observed_at>=$2 AND o.observed_at<$3`, game, since, until).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var team common.TeamID
			var obs oddsmodel.RankObservation
			var published *time.Time
			if err := rows.Scan(&team.Value, &obs.Source, &obs.Observed, &published, &obs.Rank); err != nil {
				return err
			}
			if published != nil {
				obs.Published = *published
			}
			out.Ranks[team] = append(out.Ranks[team], obs)
		}
		return rows.Err()
	})
	batch.Queue(`SELECT m.id,v.observed_at,v.venue FROM prematch_venue v
 JOIN esport_match m ON m.id=v.match_id AND m.stage_id=v.stage_id
 JOIN tournament_event e ON e.id=m.event_id JOIN game g ON g.id=e.game_id
 WHERE g.code=$1 AND COALESCE(m.actual_started_at,m.scheduled_at)>=$2 AND v.observed_at<$3
 AND v.observed_at<COALESCE(m.actual_started_at,m.scheduled_at)`, game, from, until).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var id common.MatchID
			var obs oddsmodel.VenueObservation
			if err := rows.Scan(&id.Value, &obs.Observed, &obs.Venue); err != nil {
				return err
			}
			out.Venues[id] = append(out.Venues[id], obs)
		}
		return rows.Err()
	})
	return out, executor(ctx, r.pool).SendBatch(ctx, batch).Close()
}

// PollTimes counts a match once even when several groups published it.
func (r *OddsRepository) PollTimes(ctx context.Context, game competition.GameCode, from, until time.Time) (map[common.MatchID]oddsmodel.PollTime, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
 SELECT DISTINCT ON (m.id) m.id,m.event_id,p.created_at,p.published_at IS NOT NULL
 FROM esport_match m JOIN tournament_event e ON e.id=m.event_id JOIN game g ON g.id=e.game_id
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1
 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 JOIN match_poll p ON p.match_id=m.id
 WHERE g.code=$1 AND m.status='FINISHED' AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL
 AND COALESCE(m.actual_started_at,m.scheduled_at)>=$2 AND COALESCE(m.actual_started_at,m.scheduled_at)<$3
 AND p.status<>'CANCELLED' AND p.telegram_poll_id<>'' AND p.telegram_message_id>0
 AND p.first_team_id IS NOT NULL AND p.second_team_id IS NOT NULL AND `+pollTeamsMatch+`
 AND p.created_at<LEAST(p.closes_at,m.scheduled_at,m.actual_started_at)
 AND (p.published_at IS NULL OR (p.published_at>=p.created_at
      AND p.published_at<LEAST(p.closes_at,m.scheduled_at,m.actual_started_at)))
 ORDER BY m.id,p.created_at,p.published_at NULLS LAST,p.id`, game, from, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[common.MatchID]oddsmodel.PollTime)
	for rows.Next() {
		var id common.MatchID
		var item oddsmodel.PollTime
		if err := rows.Scan(&id.Value, &item.EventID.Value, &item.CreatedAt, &item.PublicationTimeKnown); err != nil {
			return nil, err
		}
		out[id] = item
	}
	return out, rows.Err()
}
