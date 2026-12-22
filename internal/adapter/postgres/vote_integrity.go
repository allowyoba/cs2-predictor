package postgres

// Use the settlement cutoff and the last revision, including withdrawals.
// Both sides are read in one snapshot, outside active recounts.
const voteIntegrity = `
WITH settled AS (
 SELECT p.id, LEAST(p.closes_at,m.actual_started_at) AS cutoff, s.exact_points, m.first_score, m.second_score,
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
 ORDER BY r.poll_id,r.user_id,r.recorded_at DESC,r.revision_id DESC
), stored AS (
 SELECT v.poll_id,v.user_id,v.option_index,v.voted_at
 FROM settled s JOIN prediction_vote v ON v.poll_id=s.id
), checked AS (
 SELECT s.exact_points, a.points, a.kind,
        CASE s.side WHEN 1 THEN (o.first_score,o.second_score)=(s.first_score,s.second_score)
                    WHEN -1 THEN (o.second_score,o.first_score)=(s.first_score,s.second_score) END AS exact
 FROM stored v JOIN settled s ON s.id=v.poll_id
 JOIN poll_option o ON o.poll_id=v.poll_id AND o.option_index=v.option_index
 LEFT JOIN score_award a ON a.poll_id=v.poll_id AND a.user_id=v.user_id
 WHERE s.exact_points>0
)
SELECT count(l.option_index) AS votes,
       count(*) FILTER (WHERE l.option_index IS NOT NULL AND v.user_id IS NULL) AS missing,
       count(*) FILTER (WHERE v.user_id IS NOT NULL AND
         (l.option_index,l.recorded_at) IS DISTINCT FROM (v.option_index,v.voted_at)) AS mismatched,
       (SELECT count(*) FROM checked WHERE points>exact_points
        OR (exact AND (kind IS DISTINCT FROM 'EXACT_SCORE' OR points IS DISTINCT FROM exact_points))
        OR (NOT exact AND kind='EXACT_SCORE')) AS incorrect,
       (SELECT count(*) FROM early_telegram_vote WHERE received_at<now()-interval '5 minutes') AS buffered
FROM latest l FULL JOIN stored v USING(poll_id,user_id)`
