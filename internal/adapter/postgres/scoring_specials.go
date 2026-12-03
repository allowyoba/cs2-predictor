package postgres

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"time"

	"golang.org/x/sync/errgroup"

	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

// AnnualSpecials calculates chronology and team metrics within the chat's local-year
// boundaries.
//
// The independent queries run concurrently against the pool. Don't call this inside
// RunInTx: pgx.Tx isn't safe for concurrent use. DigestScheduler reads these metrics
// before its claim/enqueue transaction.
func (r *ScoringRepository) AnnualSpecials(ctx context.Context, chatID common.ChatID, year int) (scoring.AnnualSpecials, error) {
	zone, err := r.chatTimezone(ctx, chatID)
	if err != nil {
		return scoring.AnnualSpecials{}, err
	}
	from := time.Date(year, time.January, 1, 0, 0, 0, 0, zone).UTC()
	until := time.Date(year+1, time.January, 1, 0, 0, 0, 0, zone).UTC()

	var baselines []scoring.ComebackBaseline
	var streak *scoring.CorrectStreakInsight
	var synergy *scoring.TeamSynergyInsight

	group, gctx := errgroup.WithContext(ctx)
	group.Go(func() (err error) {
		baselines, err = r.comebackBaselines(gctx, chatID, from, until)
		return err
	})
	group.Go(func() (err error) {
		streak, err = r.longestCorrectStreak(gctx, chatID, from, until)
		return err
	})
	group.Go(func() (err error) {
		synergy, err = r.bestTeamSynergy(gctx, chatID, from, until)
		return err
	})
	if err := group.Wait(); err != nil {
		return scoring.AnnualSpecials{}, err
	}

	return scoring.AnnualSpecials{
		ComebackBaselines: baselines,
		LongestStreak:     streak,
		BestTeamSynergy:   synergy,
	}, nil
}

func (r *ScoringRepository) comebackBaselines(ctx context.Context, chatID common.ChatID, from, until time.Time) ([]scoring.ComebackBaseline, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
WITH year_votes AS (
    SELECT v.user_id,
           p.id AS poll_id,
           COALESCE(m.actual_started_at, m.scheduled_at) AS played_at
      FROM prediction_vote v
      JOIN match_poll p ON p.id = v.poll_id
      JOIN esport_match m ON m.id = p.match_id
     WHERE p.chat_id = $1
       AND m.status = 'FINISHED'
       AND COALESCE(m.actual_started_at, m.scheduled_at) >= $2
       AND COALESCE(m.actual_started_at, m.scheduled_at) < $3
), numbered AS (
    SELECT y.*,
           row_number() OVER (PARTITION BY y.user_id ORDER BY y.played_at, y.poll_id) AS rn,
           count(*) OVER (PARTITION BY y.user_id) AS total_predictions
      FROM year_votes y
), baselines AS (
    SELECT user_id, played_at AS baseline_at
      FROM numbered
     WHERE rn = $4
       AND total_predictions >= $5
), points_at_baseline AS (
    SELECT b.user_id AS candidate_id,
           y.user_id,
           COALESCE(SUM(a.points), 0)::int AS points
      FROM baselines b
      JOIN year_votes y ON y.played_at <= b.baseline_at
      LEFT JOIN score_award a ON a.poll_id = y.poll_id AND a.user_id = y.user_id
     GROUP BY b.user_id, y.user_id
), candidate_points AS (
    SELECT b.user_id,
           COALESCE(p.points, 0) AS points
      FROM baselines b
      LEFT JOIN points_at_baseline p
        ON p.candidate_id = b.user_id AND p.user_id = b.user_id
), baseline_ranks AS (
    SELECT cp.user_id,
           (1 + COUNT(DISTINCT p.points) FILTER (WHERE p.points > cp.points))::int AS rank
      FROM candidate_points cp
      JOIN points_at_baseline p ON p.candidate_id = cp.user_id
     GROUP BY cp.user_id, cp.points
)
SELECT r.user_id, COALESCE(NULLIF(u.nickname, ''), u.display_name), r.rank
  FROM baseline_ranks r
  JOIN telegram_user u ON u.id = r.user_id
 ORDER BY r.user_id`, chatID.Value, from, until, scoring.AnnualComebackBaselineVotes, scoring.AnnualComebackMinPredictions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.ComebackBaseline
	for rows.Next() {
		var item scoring.ComebackBaseline
		if err := rows.Scan(&item.UserID.Value, &item.DisplayName, &item.Rank); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *ScoringRepository) longestCorrectStreak(ctx context.Context, chatID common.ChatID, from, until time.Time) (*scoring.CorrectStreakInsight, error) {
	var item scoring.CorrectStreakInsight
	err := executor(ctx, r.pool).QueryRow(ctx, `
WITH vote_results AS (
    SELECT v.user_id,
           COALESCE(NULLIF(u.nickname, ''), u.display_name) AS display_name,
           p.id AS poll_id,
           COALESCE(m.actual_started_at, m.scheduled_at) AS played_at,
           COALESCE(a.kind IN ('EXACT_SCORE','OUTCOME'), false) AS correct
      FROM prediction_vote v
      JOIN match_poll p ON p.id = v.poll_id
      JOIN esport_match m ON m.id = p.match_id
      JOIN telegram_user u ON u.id = v.user_id
      LEFT JOIN score_award a ON a.poll_id = v.poll_id AND a.user_id = v.user_id
     WHERE p.chat_id = $1
       AND m.status = 'FINISHED'
       AND COALESCE(m.actual_started_at, m.scheduled_at) >= $2
       AND COALESCE(m.actual_started_at, m.scheduled_at) < $3
), marked AS (
    SELECT r.*,
           SUM(CASE WHEN correct THEN 0 ELSE 1 END)
             OVER (PARTITION BY user_id ORDER BY played_at, poll_id ROWS UNBOUNDED PRECEDING) AS grp
      FROM vote_results r
), runs AS (
    SELECT user_id, display_name, COUNT(*)::int AS streak
      FROM marked
     WHERE correct
     GROUP BY user_id, display_name, grp
)
SELECT user_id, display_name, streak
  FROM runs
 ORDER BY streak DESC, user_id
 LIMIT 1`, chatID.Value, from, until).Scan(&item.UserID.Value, &item.DisplayName, &item.Streak)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *ScoringRepository) bestTeamSynergy(ctx context.Context, chatID common.ChatID, from, until time.Time) (*scoring.TeamSynergyInsight, error) {
	var item scoring.TeamSynergyInsight
	err := executor(ctx, r.pool).QueryRow(ctx, `
WITH picks AS (
    SELECT v.user_id,
           COALESCE(NULLIF(u.nickname, ''), u.display_name) AS display_name,
           CASE
             WHEN po.first_score > po.second_score THEN mt1.team_id
             WHEN po.second_score > po.first_score THEN mt2.team_id
           END AS predicted_team_id,
           CASE
             WHEN m.first_score > m.second_score THEN mt1.team_id
             WHEN m.second_score > m.first_score THEN mt2.team_id
           END AS actual_team_id
      FROM prediction_vote v
      JOIN match_poll p ON p.id = v.poll_id
      JOIN poll_option po ON po.poll_id = v.poll_id AND po.option_index = v.option_index
      JOIN esport_match m ON m.id = p.match_id
      JOIN telegram_user u ON u.id = v.user_id
      LEFT JOIN match_team mt1 ON mt1.match_id = m.id AND mt1.position = 1
      LEFT JOIN match_team mt2 ON mt2.match_id = m.id AND mt2.position = 2
     WHERE p.chat_id = $1
       AND m.status = 'FINISHED'
       AND m.first_score IS NOT NULL
       AND m.second_score IS NOT NULL
       AND COALESCE(m.actual_started_at, m.scheduled_at) >= $2
       AND COALESCE(m.actual_started_at, m.scheduled_at) < $3
), grouped AS (
    SELECT p.user_id,
           p.display_name,
           p.predicted_team_id AS team_id,
           COUNT(*)::int AS predictions,
           COUNT(*) FILTER (WHERE p.predicted_team_id = p.actual_team_id)::int AS correct
      FROM picks p
     WHERE p.predicted_team_id IS NOT NULL
     GROUP BY p.user_id, p.display_name, p.predicted_team_id
    HAVING COUNT(*) >= $4
       AND COUNT(*) FILTER (WHERE p.predicted_team_id = p.actual_team_id) >= 3
)
SELECT g.user_id, g.display_name, t.name, g.correct, g.predictions
  FROM grouped g
  JOIN team t ON t.id = g.team_id
 ORDER BY (g.correct::numeric / g.predictions) DESC,
          g.correct DESC,
          g.predictions DESC,
          g.user_id
 LIMIT 1`, chatID.Value, from, until, scoring.AnnualTeamMinPredictions).Scan(
		&item.UserID.Value, &item.DisplayName, &item.TeamName, &item.Correct, &item.Predictions)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// EventSpecials computes the per-user numbers a tournament recap needs that
// a leaderboard aggregate can't answer, in one pass: they all depend on
// either the chat's other votes on the same poll (who went against the
// crowd, who was the only one right) or on the chronology of one person's
// calls (the longest unbroken run).
//
// One query rather than three: every part starts from the same set of this
// chat's settled votes on this tournament, and re-reading it three times
// would be the expensive half of the work done twice over.
func (r *ScoringRepository) EventSpecials(ctx context.Context, chatID common.ChatID, eventID common.EventID) (scoring.EventSpecials, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
WITH event_votes AS (
    SELECT v.user_id,
           COALESCE(NULLIF(u.nickname, ''), u.display_name) AS display_name,
           p.id AS poll_id,
           COALESCE(m.actual_started_at, m.scheduled_at) AS played_at,
           COALESCE(a.kind IN ('EXACT_SCORE','OUTCOME'), false) AS correct,
           -- Which side this vote backed, derived from the option's own
           -- scoreline: the higher number is the predicted winner.
           CASE WHEN o.first_score > o.second_score THEN 1 ELSE 2 END AS picked_side
      FROM prediction_vote v
      JOIN match_poll p ON p.id = v.poll_id
      JOIN esport_match m ON m.id = p.match_id
      JOIN poll_option o ON o.poll_id = v.poll_id AND o.option_index = v.option_index
      JOIN telegram_user u ON u.id = v.user_id
      LEFT JOIN score_award a ON a.poll_id = v.poll_id AND a.user_id = v.user_id
     WHERE p.chat_id = $1
       AND m.event_id = $2
       AND m.status = 'FINISHED'
), poll_shape AS (
    -- Per poll: how many backed each side, and how many got it right at
    -- all. Both are what turn one vote into "went against the crowd" and
    -- "was the only one who saw it".
    SELECT poll_id,
           COUNT(*) FILTER (WHERE picked_side = 1) AS side_one,
           COUNT(*) FILTER (WHERE picked_side = 2) AS side_two,
           COUNT(*) FILTER (WHERE correct) AS correct_voters,
           COUNT(*) AS voters
      FROM event_votes
     GROUP BY poll_id
), marked AS (
    SELECT e.*,
           SUM(CASE WHEN e.correct THEN 0 ELSE 1 END)
             OVER (PARTITION BY e.user_id ORDER BY e.played_at, e.poll_id ROWS UNBOUNDED PRECEDING) AS grp
      FROM event_votes e
), runs AS (
    SELECT user_id, grp, COUNT(*)::int AS streak
      FROM marked
     WHERE correct
     GROUP BY user_id, grp
), streaks AS (
    SELECT user_id, MAX(streak) AS longest_streak
      FROM runs
     GROUP BY user_id
)
SELECT e.user_id,
       MIN(e.display_name) AS display_name,
       COUNT(*) FILTER (
           WHERE e.correct
             AND ((e.picked_side = 1 AND s.side_one < s.side_two)
               OR (e.picked_side = 2 AND s.side_two < s.side_one))
       )::int AS contrarian_wins,
       -- "The only one who saw it" needs a crowd to be alone against:
       -- in a poll two people voted on, being the only one right is a coin
       -- flip, and in a chat with a single voter it is every correct pick.
       COUNT(*) FILTER (WHERE e.correct AND s.correct_voters = 1 AND s.voters >= 3)::int AS lone_correct,
       COUNT(DISTINCT e.poll_id)::int AS voted_polls,
       COALESCE(MAX(st.longest_streak), 0)::int AS longest_streak
  FROM event_votes e
  JOIN poll_shape s ON s.poll_id = e.poll_id
  LEFT JOIN streaks st ON st.user_id = e.user_id
 GROUP BY e.user_id
 ORDER BY e.user_id`, chatID.Value, eventID.Value)
	if err != nil {
		return scoring.EventSpecials{}, err
	}
	defer rows.Close()

	var out scoring.EventSpecials
	for rows.Next() {
		var u scoring.EventUserSpecials
		if err := rows.Scan(&u.UserID.Value, &u.DisplayName, &u.ContrarianWins, &u.LoneCorrect, &u.VotedPolls, &u.LongestStreak); err != nil {
			return scoring.EventSpecials{}, err
		}
		out.Users = append(out.Users, u)
	}
	if err := rows.Err(); err != nil {
		return scoring.EventSpecials{}, err
	}

	// The poll count is the tournament's, not any one person's: "voted in
	// every match" has to be measured against all of them, including the
	// ones nobody voted in.
	if err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT COUNT(*)::int
		  FROM match_poll p
		  JOIN esport_match m ON m.id = p.match_id
		 WHERE p.chat_id = $1 AND m.event_id = $2 AND m.status = 'FINISHED'`,
		chatID.Value, eventID.Value).Scan(&out.TotalPolls); err != nil {
		return scoring.EventSpecials{}, err
	}
	return out, nil
}
