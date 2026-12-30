package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

// A correct underdog pick needs a complete line captured before the
// deadline. Compare the sum of implied probabilities for each side.
const weekPicks = `
 WITH settled AS (` + settledGroupPolls + `)
 SELECT s.game,s.deadline,sign(po.first_score-po.second_score)=sign(s.first_score-s.second_score),
 COALESCE(sign(po.first_score-po.second_score)*price.gap<0,false)
 FROM settled s JOIN prediction_vote v ON v.poll_id=s.id AND v.user_id=$3
 JOIN poll_option po ON po.poll_id=s.id AND po.option_index=v.option_index
 LEFT JOIN LATERAL (
  SELECT sum(sign(o.first_score-o.second_score)::numeric/pr.price_cents) gap
  FROM poll_odds_snapshot os JOIN poll_option o ON o.poll_id=os.poll_id
  LEFT JOIN poll_option_odds pr ON pr.poll_id=o.poll_id AND pr.option_index=o.option_index
  WHERE os.poll_id=s.id AND os.observed_at<s.deadline AND (os.trained_before IS NULL OR os.trained_before<=s.deadline)
  HAVING count(*)=count(pr.price_cents) AND bool_or(o.first_score>o.second_score) AND bool_or(o.first_score<o.second_score)
 ) price ON true
 WHERE s.deadline>=$4 AND s.deadline<$5 ORDER BY s.deadline,s.id`

func (r *ScoringRepository) Week(ctx context.Context, id common.ChatID, user common.UserID, now time.Time, offset int) (scoring.WeekReport, error) {
	var w scoring.WeekReport
	zone, err := r.chatTimezone(ctx, id)
	if err != nil {
		return w, err
	}
	w.Start, w.End = scoring.WeekBounds(now, zone, offset)
	ex := executor(ctx, r.pool)
	rows, err := ex.Query(ctx, weekPicks, id.Value, now, user.Value, w.Start, w.End)
	if err != nil {
		return w, err
	}
	picks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoring.WeekPick, error) {
		var p scoring.WeekPick
		err := row.Scan(&p.Game, &p.PlayedAt, &p.Correct, &p.Upset)
		return p, err
	})
	if err != nil {
		return w, err
	}
	w.Count(picks)
	err = ex.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM match_poll p JOIN prediction_vote v ON v.poll_id=p.id
 JOIN match_settlement ms ON ms.poll_id=p.id JOIN esport_match m ON m.id=p.match_id
 WHERE p.chat_id=$1 AND v.user_id=$2 AND p.status='CLOSED' AND LEAST(p.closes_at,m.actual_started_at)<$3)`, id.Value, user.Value, w.Start).Scan(&w.Earlier)
	return w, err
}
