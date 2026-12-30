package postgres

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

const noRecordedVote = `
 AND NOT EXISTS (SELECT 1 FROM prediction_vote v WHERE v.poll_id=p.id AND v.user_id=$1)
 AND NOT EXISTS (SELECT 1 FROM early_telegram_vote v WHERE v.telegram_poll_id=p.telegram_poll_id AND v.user_id=$1)
`

const unvotedSubscription = ` AND m.scheduled_at=p.closes_at` + noRecordedVote + visiblePollSubscription

// Names are read only after the caller has checked current membership.
func (r *ScoringRepository) PlayerGroups(ctx context.Context, user common.UserID, now time.Time) ([]common.ChatID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
 WITH history AS (
 SELECT p.chat_id,max(v.voted_at) recent FROM prediction_vote v
 JOIN match_poll p ON p.id=v.poll_id
 WHERE v.user_id=$1 AND p.status<>'CANCELLED' GROUP BY p.chat_id
 UNION ALL
 SELECT d.chat_id,max(d.accepted_at) FROM player_duel d
 WHERE $1 IN (d.host_id,d.guest_id) AND d.accepted_at IS NOT NULL GROUP BY d.chat_id
 ), known AS (
 SELECT h.chat_id,max(h.recent) recent FROM history h
 JOIN telegram_chat c ON c.id=h.chat_id AND c.active GROUP BY h.chat_id
 ), due AS (SELECT p.chat_id,min(p.closes_at) closes `+openPollJoins+unvotedSubscription+` GROUP BY p.chat_id)
 SELECT k.chat_id FROM known k LEFT JOIN due d ON d.chat_id=k.chat_id
 ORDER BY d.closes NULLS LAST,k.recent DESC,k.chat_id LIMIT 100`, user.Value, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (common.ChatID, error) {
		var id common.ChatID
		err := row.Scan(&id.Value)
		return id, err
	})
}

func (r *ScoringRepository) PlayerDay(ctx context.Context, user common.UserID, id common.ChatID, now time.Time, zone *time.Location, page int) (scoring.PlayerDay, error) {
	var day scoring.PlayerDay
	if page < 0 || page > 1000 {
		return day, errors.New("invalid player page")
	}
	err := readSnapshot(ctx, r.pool, func(ctx context.Context) error {
		var err error
		day, err = r.playerDay(ctx, user, id, now, zone, page)
		return err
	})
	return day, err
}

func (r *ScoringRepository) playerDay(ctx context.Context, user common.UserID, id common.ChatID, now time.Time, zone *time.Location, page int) (scoring.PlayerDay, error) {
	var day scoring.PlayerDay
	local := now.In(zone)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, zone)
	end := start.AddDate(0, 0, 1)
	rows, err := executor(ctx, r.pool).Query(ctx, `
 SELECT c.id,c.title,`+pollTeamNames+`,p.closes_at,p.telegram_message_id,p.topic_id
 `+openPollJoins+unvotedSubscription+`
 AND p.chat_id=$3 ORDER BY p.closes_at,p.id LIMIT $4 OFFSET $5`, user.Value, now, id.Value, scoring.PlayerPageSize+1, page*scoring.PlayerPageSize)
	if err != nil {
		return day, err
	}
	day.Open, err = scanPendingPolls(rows)
	if err != nil {
		return day, err
	}
	day.Waiting, err = r.ScopedActivePredictions(ctx, user, "", &id, 3)
	if err != nil {
		return day, err
	}
	if err = r.playerRank(ctx, user, id, start, end, &day); err != nil {
		return day, err
	}
	if day.SettledToday > 0 {
		day.Results, err = r.playerResults(ctx, user, id, start, end)
	}
	return day, err
}

func (r *ScoringRepository) playerRank(ctx context.Context, user common.UserID, id common.ChatID, from, until time.Time, day *scoring.PlayerDay) error {
	err := executor(ctx, r.pool).QueryRow(ctx, `
 WITH finished AS MATERIALIZED (
 SELECT p.id,v.user_id,ms.settled_at,COALESCE(a.points,0) points,a.kind='EXACT_SCORE' exact,
        c.exact_tiebreak,COALESCE(m.actual_started_at,m.scheduled_at) played,
        (`+predictedWinnerTeamSQL+`) IS NOT DISTINCT FROM (`+actualWinnerTeamSQL+`) correct
 FROM match_poll p JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 JOIN match_settlement ms ON ms.poll_id=p.id AND NOT ms.needs_vote_recount
 JOIN esport_match m ON m.id=p.match_id
 JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
 JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
 JOIN prediction_vote v ON v.poll_id=p.id
 JOIN poll_option po ON po.poll_id=p.id AND po.option_index=v.option_index
 LEFT JOIN score_award a ON a.poll_id=p.id AND a.user_id=v.user_id
 WHERE p.chat_id=$2 AND p.status='CLOSED' AND `+matchingPollSides+`
 AND m.status='FINISHED' AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL
 ), ranks AS (
 SELECT user_id,sum(points) points,count(*) predictions,count(*) FILTER(WHERE correct) correct,
 count(*) FILTER(WHERE exact) exact,count(*) FILTER(WHERE settled_at>=$3 AND settled_at<$4) today,
 COALESCE(sum(points) FILTER(WHERE settled_at>=$3 AND settled_at<$4),0) points_today,
 dense_rank() OVER(ORDER BY sum(points) DESC,count(*) FILTER(WHERE exact_tiebreak AND exact) DESC) pos
 FROM finished GROUP BY user_id
 ), before_day AS (
 SELECT user_id,dense_rank() OVER(ORDER BY sum(points) DESC,count(*) FILTER(WHERE exact_tiebreak AND exact) DESC) pos
 FROM finished WHERE settled_at<$3 GROUP BY user_id
 ), recent AS (
 SELECT count(*) FILTER(WHERE NOT correct) OVER(ORDER BY played DESC,id DESC ROWS UNBOUNDED PRECEDING) misses
 FROM finished WHERE user_id=$1
 )
 SELECT r.points,r.predictions,r.correct,r.exact,r.today,r.points_today,r.pos,b.pos,
 (SELECT count(*) FROM recent WHERE misses=0)
 FROM ranks r LEFT JOIN before_day b ON b.user_id=r.user_id WHERE r.user_id=$1`,
		user.Value, id.Value, from, until).Scan(&day.Standing.Points, &day.Standing.Predictions, &day.Standing.CorrectPredictions, &day.Standing.ExactPredictions, &day.SettledToday, &day.PointsToday, &day.Standing.Rank, &day.Standing.PreviousRank, &day.Streak)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	day.Standing.UserID = user
	return err
}

func (r *ScoringRepository) playerResults(ctx context.Context, user common.UserID, id common.ChatID, from, until time.Time) ([]scoring.DayResult, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
 WITH latest AS (
 SELECT p.id,p.status,p.match_id,v.option_index,p.first_team_id,p.second_team_id,ms.settled_at,ms.revision
 FROM match_poll p JOIN match_settlement ms ON ms.poll_id=p.id AND NOT ms.needs_vote_recount
 JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id=$1
 WHERE p.chat_id=$2 AND p.status='CLOSED' AND ms.settled_at>=$3 AND ms.settled_at<$4
 ORDER BY ms.settled_at DESC,p.id DESC LIMIT 3
 )
 SELECT a.name,b.name,
 CASE WHEN p.first_team_id=t2.team_id THEN po.second_score ELSE po.first_score END,
 CASE WHEN p.first_team_id=t2.team_id THEN po.first_score ELSE po.second_score END,
 m.first_score,m.second_score,COALESCE(w.points,0),p.revision>1,
 `+voteTotals+`
 FROM latest p JOIN esport_match m ON m.id=p.match_id AND m.status='FINISHED'
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1 JOIN team a ON a.id=t1.team_id
 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2 JOIN team b ON b.id=t2.team_id
 JOIN poll_option po ON po.poll_id=p.id AND po.option_index=p.option_index
 LEFT JOIN score_award w ON w.poll_id=p.id AND w.user_id=$1
 `+voteTally+`
 WHERE `+pollTeamsMatch+` AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL
 ORDER BY p.settled_at DESC,p.id DESC`, user.Value, id.Value, from, until)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoring.DayResult, error) {
		var x scoring.DayResult
		var first, second int
		err := row.Scan(&x.First, &x.Second, &x.Predicted.First, &x.Predicted.Second, &x.Actual.First, &x.Actual.Second, &x.Points, &x.Corrected, &x.Same, &x.Total, &first, &second)
		x.Consensus = scoring.Consensus(x.Total, x.Same, first, second, x.Predicted)
		return x, err
	})
}
