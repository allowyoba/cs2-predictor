package postgres

import (
	"context"
	"slices"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

const beforeStart = `LEAST(p.closes_at,m.actual_started_at)`

const comparisonOrder = `(CASE
 WHEN (t1.team_id,t2.team_id)=(p.first_team_id,p.second_team_id) THEN 1
 WHEN (t2.team_id,t1.team_id)=(p.first_team_id,p.second_team_id) THEN -1
 ELSE verified_result_team_order(t1.team_id,t2.team_id,p.first_team_id,p.second_team_id) END)`

const comparisonPolls = `
 SELECT p.id,p.match_id,g.code AS game,m.series_kind,m.series_size,
 ` + beforeStart + ` AS deadline,` + aiDeadline + ` AS ai_deadline,v.option_index,po.first_score AS mine_a,po.second_score AS mine_b,
 CASE WHEN ` + comparisonOrder + `=1 THEN m.first_score ELSE m.second_score END AS actual_a,
 CASE WHEN ` + comparisonOrder + `=1 THEN m.second_score ELSE m.first_score END AS actual_b
 FROM prediction_vote v
 JOIN match_poll p ON p.id=v.poll_id AND p.status='CLOSED' AND p.telegram_message_id IS NOT NULL
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 JOIN match_settlement ms ON ms.poll_id=p.id AND NOT ms.needs_vote_recount
 JOIN esport_match m ON m.id=p.match_id AND m.status='FINISHED'
 JOIN tournament_event e ON e.id=m.event_id AND e.status<>'CANCELLED'
 JOIN game g ON g.id=e.game_id
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1
 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 JOIN poll_option po ON po.poll_id=v.poll_id AND po.option_index=v.option_index
 WHERE v.user_id=$1 AND v.voted_at < ` + beforeStart + ` AND ` + beforeStart + ` <=now()
 AND p.first_team_id IS NOT NULL AND p.second_team_id IS NOT NULL AND ` + comparisonOrder + `<>0
 AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL AND m.series_size BETWEEN 1 AND 15
 AND NOT EXISTS(SELECT 1 FROM early_telegram_vote ev WHERE ev.telegram_poll_id=p.telegram_poll_id)
 AND EXISTS(SELECT 1 FROM poll_option o WHERE o.poll_id=p.id AND
  CASE WHEN ` + comparisonOrder + `=1 THEN o.first_score=m.first_score AND o.second_score=m.second_score
  ELSE o.first_score=m.second_score AND o.second_score=m.first_score END)`

const comparisonBallots = `
 SELECT b.id,v.user_id,v.option_index,o.first_score AS a,o.second_score AS b
 FROM base b JOIN prediction_vote v ON v.poll_id=b.id AND v.voted_at<b.deadline
 JOIN poll_option o ON o.poll_id=v.poll_id AND o.option_index=v.option_index`

const comparisonPicks = `
 SELECT b.game,b.series_kind,b.series_size,b.mine_a,b.mine_b,b.actual_a,b.actual_b,
 b.deadline,counts.n,counts.same,counts.left_votes,counts.right_votes,
 CASE WHEN ` + aiPublishedOrder + `=1 THEN f.first_score ELSE f.second_score END,
 CASE WHEN ` + aiPublishedOrder + `=1 THEN f.second_score ELSE f.first_score END,
 i.snapshot,i.recorded_at,
 CASE WHEN os.poll_id IS NOT NULL THEN (
  SELECT jsonb_object_agg(o.first_score::text||':'||o.second_score::text,q.price_cents)
  FROM poll_option o JOIN poll_option_odds q USING(poll_id,option_index) WHERE o.poll_id=p.id
 ) END
 FROM base b JOIN match_poll p ON p.id=b.id
 JOIN (
  SELECT v.id,count(*) AS n,count(*) FILTER(WHERE v.option_index=b.option_index) AS same,
  count(*) FILTER(WHERE v.a>v.b) AS left_votes,count(*) FILTER(WHERE v.a<v.b) AS right_votes
  FROM votes v JOIN base b ON b.id=v.id GROUP BY v.id
 ) counts ON counts.id=b.id
 LEFT JOIN ai_poll_entry x ON x.poll_id=b.id AND x.match_id=b.match_id AND x.enrolled_at<b.ai_deadline AND ` + aiOptedIn + `
 LEFT JOIN ai_prediction f ON f.match_id=x.match_id AND f.predicted_at<b.ai_deadline
 AND f.series_kind=b.series_kind AND f.series_size=b.series_size
 AND ` + aiPublishedOrder + `<>0
 LEFT JOIN poll_internal_odds_snapshot i ON i.poll_id=p.id AND i.recorded_at<b.deadline
 LEFT JOIN poll_odds_snapshot os ON os.poll_id=p.id AND os.bookmaker LIKE 'internal:%'
 AND os.trained_before<=os.observed_at AND os.observed_at<b.deadline
 AND os.fixture_id=b.match_id::text AND os.format_kind=b.series_kind AND os.format_size=b.series_size
 ORDER BY b.id`

const comparisonPeers = `
 SELECT COALESCE(game,''), COALESCE(series_kind,''), COALESCE(series_size,0),
 COALESCE(NULLIF(u.nickname,''),u.display_name,''),n,mine_outcome,mine_exact,their_outcome,their_exact
 FROM (
  SELECT b.game,b.series_kind,b.series_size,v.user_id,count(*) AS n,
   count(*) FILTER(WHERE sign(b.mine_a-b.mine_b)=sign(b.actual_a-b.actual_b)) AS mine_outcome,
   count(*) FILTER(WHERE (b.mine_a,b.mine_b)=(b.actual_a,b.actual_b)) AS mine_exact,
   count(*) FILTER(WHERE sign(v.a-v.b)=sign(b.actual_a-b.actual_b)) AS their_outcome,
   count(*) FILTER(WHERE (v.a,v.b)=(b.actual_a,b.actual_b)) AS their_exact,
   row_number() OVER (PARTITION BY b.game,b.series_kind,b.series_size ORDER BY count(*) DESC,v.user_id) AS pos
  FROM votes v JOIN base b ON b.id=v.id
  WHERE v.user_id<>$1
  GROUP BY v.user_id,GROUPING SETS((),(b.game,b.series_kind,b.series_size))
 ) ranked JOIN telegram_user u ON u.id=ranked.user_id
 WHERE pos<=30 ORDER BY game,series_kind,series_size,pos`

func (r *ScoringRepository) CompareForecasts(ctx context.Context, user common.UserID, period scoring.StatsPeriod) (scoring.ComparisonReport, error) {
	report := scoring.ComparisonReport{Groups: []scoring.ComparisonGroup{}}
	if period.ChatID == nil || period.ChatID.Value >= 0 || user.Value <= 0 {
		return report, nil
	}
	clause, extra := userPeriodClause(period)
	args := append([]any{user.Value}, extra...)
	prefix := "WITH base AS (" + comparisonPolls + clause + "), votes AS (" + comparisonBallots + ")"
	batch := &pgx.Batch{}
	batch.Queue(prefix+comparisonPicks, args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			sample, err := readComparison(rows)
			if err != nil {
				return err
			}
			report.Add(sample)
		}
		return rows.Err()
	})
	batch.Queue(prefix+comparisonPeers, args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var peer scoring.HeadToHead
			var game competition.GameCode
			var format competition.SeriesFormat
			if err := rows.Scan(&game, &format.Kind, &format.Size, &peer.Name, &peer.Count, &peer.Mine.Correct, &peer.Mine.Exact, &peer.Other.Correct, &peer.Other.Exact); err != nil {
				return err
			}
			report.AddPeer(game, format, peer)
		}
		return rows.Err()
	})
	err := executor(ctx, r.pool).SendBatch(ctx, batch).Close()
	return report, err
}

func readComparison(row pgx.Row) (scoring.ForecastSample, error) {
	var s scoring.ForecastSample
	var total, same, first, second int
	var aiA, aiB *int
	var deadline time.Time
	var recorded *time.Time
	var snapshot *oddsmodel.Snapshot
	var prices map[string]int
	if err := row.Scan(&s.Game, &s.Format.Kind, &s.Format.Size, &s.Mine.First, &s.Mine.Second, &s.Actual.First, &s.Actual.Second,
		&deadline, &total, &same, &first, &second, &aiA, &aiB, &snapshot, &recorded, &prices); err != nil {
		return s, err
	}
	if c := scoring.Consensus(total, same, first, second, s.Mine); c != nil {
		s.Majority = c.Majority
	}
	if aiA != nil && aiB != nil {
		guess := competition.MatchScore{First: *aiA, Second: *aiB}
		if slices.Contains(s.Format.PossibleScores(), guess) {
			s.AI = &guess
		}
	}
	if recorded != nil && snapshot != nil && snapshot.Version != "" && !snapshot.TrainedBefore.IsZero() && !snapshot.TrainedBefore.After(*recorded) && recorded.Before(deadline) {
		s.Model, s.Loss = oddsmodel.EvaluateSnapshot(s.Format, s.Actual, snapshot.Probabilities)
	}
	if s.Loss == nil {
		s.Model = oddsmodel.QuotedPick(s.Format, prices)
	}
	return s, nil
}
