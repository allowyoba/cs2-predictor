package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

var _ scoring.PlayerProgressReader = (*ScoringRepository)(nil)

// One snapshot for streaks, daily records and ranks. Older opponents' results
// travel as a single opening balance per player, regardless of history length.
const progressRows = `
WITH settled AS (` + settledPolls + ` AND ($1::bigint IS NULL OR p.chat_id=$1)), picks AS MATERIALIZED (
 SELECT s.id,v.user_id,s.played,(s.played AT TIME ZONE $3)::date AS day,
 sign(po.first_score-po.second_score)=sign(s.first_score-s.second_score) AS correct,
 (po.first_score,po.second_score)=(s.first_score,s.second_score) AS exact,
 COALESCE(a.points,0) AS points,a.kind='EXACT_SCORE' AS ranked_exact,COALESCE($1<0 AND s.exact_tiebreak,false) AS exact_tiebreak
 FROM settled s
 JOIN prediction_vote v ON v.poll_id=s.id
 JOIN poll_option po ON po.poll_id=s.id AND po.option_index=v.option_index
 LEFT JOIN score_award a ON a.poll_id=s.id AND a.user_id=v.user_id
 WHERE ($4='' OR s.game=$4) AND s.played<=$2 AND (COALESCE($1,0)<0 OR v.user_id=$5)
), mine AS (
 SELECT *,count(*) FILTER(WHERE NOT correct) OVER w AS miss,
 count(*) FILTER(WHERE NOT exact) OVER w AS inexact
 FROM picks WHERE user_id=$5 WINDOW w AS (ORDER BY played,id ROWS UNBOUNDED PRECEDING)
), best AS (
 SELECT day,sum(points) AS earned FROM mine GROUP BY day ORDER BY earned DESC,day LIMIT 1
), records AS (
 SELECT (SELECT count(*) FROM mine) AS predictions,(SELECT count(DISTINCT day) FROM mine) AS active_days,
 (SELECT count(*) FROM mine WHERE correct GROUP BY miss ORDER BY count(*) DESC LIMIT 1) AS streak,
 (SELECT count(*) FROM mine WHERE exact GROUP BY inexact ORDER BY count(*) DESC LIMIT 1) AS exact_streak,
 day,earned FROM best
), daily AS (
 SELECT user_id,greatest(-1,day-$6::date) AS idx,count(*) AS total,
 count(*) FILTER(WHERE correct) AS correct,count(*) FILTER(WHERE exact) AS exact,
 sum(points) AS points,count(*) FILTER(WHERE ranked_exact) AS ranked_exact,exact_tiebreak
 FROM picks GROUP BY user_id,idx,exact_tiebreak
)
SELECT d.user_id,d.idx,d.total,d.correct,d.exact,d.points,d.ranked_exact,d.exact_tiebreak,
 r.predictions,r.active_days,COALESCE(r.streak,0),COALESCE(r.exact_streak,0),to_char(r.day,'YYYY-MM-DD'),r.earned
 FROM daily d CROSS JOIN records r ORDER BY d.idx,d.user_id`

func (r *ScoringRepository) progressZone(ctx context.Context, id *common.ChatID, user common.UserID) (*time.Location, error) {
	if id != nil && id.Value < 0 {
		return r.chatTimezone(ctx, *id)
	}
	zone, err := NewChatRepository(r.pool).UserTimezone(ctx, user)
	if zone == nil {
		return chat.ZoneOrDefault(""), err
	}
	return chat.ZoneOrDefault(*zone), err
}

func (r *ScoringRepository) PlayerProgress(ctx context.Context, id *common.ChatID, user common.UserID, game competition.GameCode, now time.Time) (scoring.PlayerProgress, error) {
	zone, err := r.progressZone(ctx, id, user)
	if err != nil {
		return scoring.PlayerProgress{}, err
	}
	y, m, d := now.In(zone).Date()
	// The SQL index counts calendar dates, including days that are not 24 hours long.
	start := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1-scoring.ProgressDays)
	report := scoring.PlayerProgress{Timezone: zone.String(), Days: make([]scoring.ProgressDay, scoring.ProgressDays)}
	for i := range report.Days {
		report.Days[i].Date = start.AddDate(0, 0, i).Format(time.DateOnly)
	}
	rows, err := executor(ctx, r.pool).Query(ctx, progressRows, chatValue(id), now, zone.String(), string(game), user.Value, start)
	if err != nil {
		return scoring.PlayerProgress{}, err
	}
	defer rows.Close()
	board := scoring.ProgressBoard{}
	rec := &report.Records
	next := 0
	finish := func(until int) {
		if until <= next {
			return
		}
		rank := 0
		if id != nil && id.Value < 0 {
			rank = board.Place(user)
		}
		for next < until {
			report.Days[next].Rank = rank
			next++
		}
	}
	for rows.Next() {
		var player common.UserID
		var idx, rankedExact int
		var day scoring.ProgressDay
		var tie bool
		if err := rows.Scan(&player.Value, &idx, &day.Predictions, &day.Correct, &day.Exact, &day.Points, &rankedExact, &tie,
			&rec.Predictions, &rec.ActiveDays, &rec.LongestRun, &rec.ExactRun, &rec.BestDay, &rec.BestPoints); err != nil {
			return scoring.PlayerProgress{}, err
		}
		if idx >= len(report.Days) {
			continue
		}
		finish(idx)
		board.Add(player, day.Points, rankedExact, day.Predictions, tie)
		if idx >= 0 && player == user {
			day.Date = report.Days[idx].Date
			report.Days[idx] = day
		}
	}
	if err := rows.Err(); err != nil {
		return scoring.PlayerProgress{}, err
	}
	finish(len(report.Days))
	return report, nil
}
