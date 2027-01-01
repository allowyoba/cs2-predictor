package postgres

import (
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
)

type awardCheck struct {
	Size, Exact, Side, Total  int
	Kind                      competition.SeriesKind
	Mode                      competition.PointsMode
	Home, Away, First, Second *int
	Points                    *int
	Award                     *scoring.AwardKind
}

func (c awardCheck) inconsistent() bool {
	if c.First == nil || c.Second == nil || c.Home == nil || c.Away == nil || c.Side == 0 {
		return true
	}
	actual := competition.MatchScore{First: *c.Home, Second: *c.Away}
	if c.Side < 0 {
		actual.First, actual.Second = actual.Second, actual.First
	}
	format := competition.SeriesFormat{Kind: c.Kind, Size: c.Size}
	predicted := competition.MatchScore{First: *c.First, Second: *c.Second}
	points, kind, ok := scoring.CalculateWithMode(predicted, actual, format, c.Mode)
	if c.Exact != c.Mode.ExactAward(format) {
		return true
	}
	if !ok {
		return c.Points != nil || c.Award != nil
	}
	return c.Points == nil || c.Award == nil || *c.Points != points || *c.Award != kind
}

// Use the settlement cutoff and the last revision, including withdrawals.
// Both sides are read in one snapshot, outside active recounts.
const voteIntegrity = `
WITH settled AS (
 SELECT p.id, LEAST(p.closes_at,m.actual_started_at) AS cutoff, s.exact_points,p.points_mode,m.series_kind,m.series_size, m.first_score, m.second_score,
        CASE WHEN (p.first_team_id,p.second_team_id)=(t1.team_id,t2.team_id) THEN 1
             WHEN (p.first_team_id,p.second_team_id)=(t2.team_id,t1.team_id) THEN -1
             ELSE verified_result_team_order(t1.team_id,t2.team_id,p.first_team_id,p.second_team_id) END AS side
 FROM match_settlement s JOIN match_poll p ON p.id=s.poll_id
 JOIN esport_match m ON m.id=p.match_id
 LEFT JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1
 LEFT JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 WHERE p.bot_managed_deadline AND p.status='CLOSED' AND m.status='FINISHED'
   AND s.settled_at>=now()-interval '30 days' AND NOT s.needs_vote_recount
   AND NOT EXISTS (SELECT 1 FROM pending_match_settlement q WHERE q.match_id=m.id)
   AND NOT EXISTS (SELECT 1 FROM early_telegram_vote ev WHERE ev.telegram_poll_id=p.telegram_poll_id)
), latest AS (
 SELECT DISTINCT ON (r.poll_id,r.user_id) r.poll_id,r.user_id,r.option_index,r.recorded_at
 FROM settled s JOIN prediction_vote_revision r ON r.poll_id=s.id AND r.recorded_at<s.cutoff
 ORDER BY r.poll_id,r.user_id,r.revision_id DESC
), awards AS MATERIALIZED (
 -- Read the audit window by poll instead of probing both indexes per voter.
 SELECT a.poll_id,a.user_id,a.points,a.kind FROM settled s JOIN score_award a ON a.poll_id=s.id WHERE s.exact_points>0
), options AS MATERIALIZED (
 SELECT o.poll_id,o.option_index,o.first_score,o.second_score FROM settled s JOIN poll_option o ON o.poll_id=s.id WHERE s.exact_points>0
), stored AS (
 SELECT v.poll_id,v.user_id,v.option_index,v.voted_at
 FROM settled s JOIN prediction_vote v ON v.poll_id=s.id
), checked AS (
 SELECT s.series_kind kind,s.series_size size,s.points_mode mode,s.exact_points exact,coalesce(s.side,0) side,
        s.first_score home,s.second_score away,o.first_score AS "first",o.second_score AS "second",
        a.points,a.kind award,count(*) total
 FROM stored v JOIN settled s ON s.id=v.poll_id
 LEFT JOIN awards a ON a.poll_id=v.poll_id AND a.user_id=v.user_id
 LEFT JOIN options o ON o.poll_id=v.poll_id AND o.option_index=v.option_index
 WHERE s.exact_points>0
 GROUP BY 1,2,3,4,5,6,7,8,9,10,11
)
SELECT count(l.option_index) AS votes,
       count(*) FILTER (WHERE l.option_index IS NOT NULL AND v.user_id IS NULL) AS missing,
       count(*) FILTER (WHERE v.user_id IS NOT NULL AND
         (l.option_index,l.recorded_at) IS DISTINCT FROM (v.option_index,v.voted_at)) AS mismatched,
       (SELECT coalesce(jsonb_agg(to_jsonb(c)),'[]'::jsonb) FROM checked c) AS incorrect,
       (SELECT count(*) FROM early_telegram_vote WHERE received_at<now()-interval '5 minutes')
       + (SELECT count(*) FROM telegram_odds_vote_inbox WHERE received_at<now()-interval '5 minutes') AS buffered
FROM latest l FULL JOIN stored v USING(poll_id,user_id)`
