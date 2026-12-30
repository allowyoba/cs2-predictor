package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

var _ scoring.LeagueReader = (*ScoringRepository)(nil)

// Actual scores use the original poll order. A result without a closed,
// published poll and its settlement never counts as a missed opportunity.
const settledGroupPolls = settledPolls + " AND p.chat_id=$1"

const settledPolls = `
 SELECT p.id,p.chat_id,m.id AS match_id,g.code AS game,
 LEAST(p.closes_at,m.actual_started_at) AS deadline,
 COALESCE(m.actual_started_at,m.scheduled_at,p.closes_at) AS played,c.exact_tiebreak,
 CASE WHEN p.first_team_id=mt2.team_id THEN m.second_score ELSE m.first_score END AS first_score,
 CASE WHEN p.first_team_id=mt2.team_id THEN m.first_score ELSE m.second_score END AS second_score
 FROM match_poll p
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 JOIN match_settlement ms ON ms.poll_id=p.id
 JOIN esport_match m ON m.id=p.match_id AND m.status='FINISHED'
 JOIN tournament_event e ON e.id=m.event_id JOIN game g ON g.id=e.game_id
 JOIN match_team mt1 ON mt1.match_id=m.id AND mt1.position=1
 JOIN match_team mt2 ON mt2.match_id=m.id AND mt2.position=2
 WHERE p.status='CLOSED' AND p.telegram_poll_id IS NOT NULL
 AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL
 AND ms.settled_at<=$2 AND LEAST(p.closes_at,m.actual_started_at)<=$2 AND ` + matchingPollSides

const seasonRows = `
 WITH settled AS (` + settledGroupPolls + `), numbered AS (
 SELECT s.*,date_trunc('month',s.deadline AT TIME ZONE $3) AS season,
  rank() OVER(ORDER BY s.deadline) AS seq FROM settled s
 ), calendar AS (
 SELECT season,count(*) polls,min(seq) AS first_seq FROM numbered GROUP BY season
 ), picks AS (
 SELECT n.season,v.user_id,count(*) played,
  count(*) FILTER(WHERE sign(po.first_score-po.second_score)=sign(n.first_score-n.second_score)) correct,
  min(min(n.seq)) OVER(PARTITION BY v.user_id) AS joined
 FROM numbered n JOIN prediction_vote v ON v.poll_id=n.id
 JOIN poll_option po ON po.poll_id=n.id AND po.option_index=v.option_index
 GROUP BY n.season,v.user_id
 )
 SELECT c.season AT TIME ZONE $3,c.polls,COALESCE(p.user_id,0),COALESCE(NULLIF(u.nickname,''),u.display_name,''),
 COALESCE(p.played,0),COALESCE(p.correct,0),c.polls-GREATEST(0,p.joined-c.first_seq)
 FROM calendar c LEFT JOIN picks p USING(season) LEFT JOIN telegram_user u ON u.id=p.user_id
 ORDER BY c.season,p.user_id`

func (r *ScoringRepository) League(ctx context.Context, id common.ChatID, user common.UserID, now time.Time, offset int) (scoring.LeagueTable, error) {
	zone, err := r.chatTimezone(ctx, id)
	if err != nil {
		return scoring.LeagueTable{}, err
	}
	rows, err := executor(ctx, r.pool).Query(ctx, seasonRows, id.Value, now, zone.String())
	if err != nil {
		return scoring.LeagueTable{}, err
	}
	defer rows.Close()
	var seasons []scoring.LeagueSeason
	for rows.Next() {
		var start time.Time
		var count int
		var p scoring.LeaguePlayer
		if err := rows.Scan(&start, &count, &p.User.Value, &p.Name, &p.Played, &p.Correct, &p.Available); err != nil {
			return scoring.LeagueTable{}, err
		}
		if len(seasons) == 0 || !seasons[len(seasons)-1].Month.Equal(start) {
			seasons = append(seasons, scoring.LeagueSeason{Month: start.In(zone), Polls: count})
		}
		if p.User.Value != 0 {
			s := &seasons[len(seasons)-1]
			s.Players = append(s.Players, p)
		}
	}
	if err := rows.Err(); err != nil {
		return scoring.LeagueTable{}, err
	}
	local := now.In(zone)
	month := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, zone)
	if len(seasons) == 0 || seasons[len(seasons)-1].Month.Before(month) {
		seasons = append(seasons, scoring.LeagueSeason{Month: month})
	}
	return scoring.LeagueHistory(seasons, user, month, offset), nil
}
