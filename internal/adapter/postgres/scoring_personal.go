package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

const userStatsQuery = scoringAggregateSelect + `
	  FROM prediction_vote v
	  JOIN match_poll p ON p.id = v.poll_id
	  JOIN telegram_chat c ON c.id = p.chat_id
	  JOIN esport_match m ON m.id = p.match_id
	  JOIN telegram_user u ON u.id = v.user_id
	  LEFT JOIN score_award a ON a.poll_id = v.poll_id AND a.user_id = v.user_id
	 WHERE v.user_id = $1 AND m.status = 'FINISHED'`

// userPeriodClause applies a personal-statistics period to each vote in the
// timezone of the group where that vote was cast. This matters near midnight
// when one person participates in multiple chats configured for different
// regions.
func userPeriodClause(period scoring.StatsPeriod) (string, []any) {
	var args []any
	next := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args)+1)
	}
	var clause string
	switch period.Kind {
	case scoring.PeriodEvent:
		clause = " AND m.event_id = " + next(period.EventID.Value)
	case scoring.PeriodYear:
		clause = " AND EXTRACT(YEAR FROM timezone(c.timezone, COALESCE(m.actual_started_at, m.scheduled_at)))::int = " + next(period.Year)
		if period.Through > 0 {
			clause += " AND EXTRACT(MONTH FROM timezone(c.timezone, COALESCE(m.actual_started_at, m.scheduled_at)))::int <= " + next(int(period.Through))
		}
	case scoring.PeriodMonth:
		clause = " AND EXTRACT(YEAR FROM timezone(c.timezone, COALESCE(m.actual_started_at, m.scheduled_at)))::int = " + next(period.Year) +
			" AND EXTRACT(MONTH FROM timezone(c.timezone, COALESCE(m.actual_started_at, m.scheduled_at)))::int = " + next(int(period.Month))
	}
	// The user queries span every chat, so this is where narrowing to one
	// of them belongs; periodClause's own $1 is already a chat.
	if period.ChatID != nil {
		clause += " AND p.chat_id = " + next(period.ChatID.Value)
	}
	return clause + gameClause(period.Game, next) + teamClause(period.TeamIDs, next) + followClause(period, next), args
}

// UserStats aggregates one Telegram user's finished predictions across every
// group chat. A vote in two different chats is intentionally counted twice,
// because those are two separate poll participations; tournament_count stays
// deduplicated by event ID across chats.
func (r *ScoringRepository) UserStats(ctx context.Context, userID common.UserID, period scoring.StatsPeriod) (*scoring.UserStanding, error) {
	s, err := r.UserStatsSummary(ctx, userID, period)
	if err != nil || s == nil {
		return s, err
	}
	clause, extraArgs := userPeriodClause(period)
	args := append([]any{userID.Value}, extraArgs...)
	medals, err := r.periodMedals(ctx, "em.user_id", args, clause)
	if err != nil {
		return nil, err
	}
	mc := medals[s.UserID]
	s.GoldMedals, s.SilverMedals, s.BronzeMedals = mc.Gold, mc.Silver, mc.Bronze
	s.AI, err = r.UserAIComparison(ctx, userID, period)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (r *ScoringRepository) UserStatsSummary(ctx context.Context, userID common.UserID, period scoring.StatsPeriod) (*scoring.UserStanding, error) {
	clause, extraArgs := userPeriodClause(period)
	args := append([]any{userID.Value}, extraArgs...)

	var s scoring.UserStanding
	var userVal int64
	err := executor(ctx, r.pool).QueryRow(ctx, userStatsQuery+clause+` GROUP BY u.id, u.display_name`, args...).Scan(
		&userVal, &s.DisplayName, &s.Points, &s.ExactPredictions, &s.CorrectPredictions, &s.Predictions, &s.Tournaments,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.UserID = common.UserID{Value: userVal}
	return &s, nil
}

// UserChatStats powers the "by chats" screen in a private conversation with
// the bot. Only chats where the user voted on a finished match are
// returned, newest activity first.
func (r *ScoringRepository) UserChatStats(ctx context.Context, userID common.UserID) ([]scoring.UserChatStanding, error) {
	return r.UserChatStatsForPeriod(ctx, userID, scoring.StatsPeriod{})
}

func (r *ScoringRepository) UserChatStatsForPeriod(ctx context.Context, userID common.UserID, period scoring.StatsPeriod) ([]scoring.UserChatStanding, error) {
	clause, extraArgs := userPeriodClause(period)
	args := append([]any{userID.Value}, extraArgs...)
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT c.id, c.title,
		       COALESCE(SUM(a.points), 0) AS points,
		       COUNT(a.poll_id) FILTER (WHERE a.kind IN ('EXACT_SCORE','OUTCOME')) AS correct_count,
		       COUNT(DISTINCT v.poll_id) AS prediction_count,
		       COUNT(DISTINCT m.event_id) AS tournament_count
		  FROM prediction_vote v
		  JOIN match_poll p ON p.id = v.poll_id
		  JOIN telegram_chat c ON c.id = p.chat_id
		  JOIN esport_match m ON m.id = p.match_id
		  LEFT JOIN score_award a ON a.poll_id = v.poll_id AND a.user_id = v.user_id
		 WHERE v.user_id = $1
		   AND m.status = 'FINISHED'`+clause+`
		 GROUP BY c.id, c.title
		 ORDER BY MAX(COALESCE(m.actual_started_at, m.scheduled_at)) DESC NULLS LAST, c.title, c.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.UserChatStanding
	for rows.Next() {
		var row scoring.UserChatStanding
		if err := rows.Scan(&row.ChatID.Value, &row.ChatTitle, &row.Points, &row.CorrectPredictions, &row.Predictions, &row.Tournaments); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *ScoringRepository) UserPredictionChats(ctx context.Context, userID common.UserID) ([]scoring.UserChatStanding, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT c.id, c.title, COUNT(*) FILTER (WHERE m.status='FINISHED'),
		       COALESCE(array_agg(DISTINCT g.code::text ORDER BY g.code::text) FILTER (WHERE m.status<>'FINISHED'), '{}')
		FROM prediction_vote v
		JOIN match_poll p ON p.id=v.poll_id
		JOIN telegram_chat c ON c.id=p.chat_id
		JOIN esport_match m ON m.id=p.match_id
		JOIN tournament_event e ON e.id=m.event_id
		JOIN game g ON g.id=e.game_id
		WHERE v.user_id=$1 AND (
			m.status='FINISHED' OR
			(c.active AND p.status<>'CANCELLED' AND m.status NOT IN ('CANCELLED','FORFEIT'))
		)
		GROUP BY c.id, c.title
		ORDER BY MAX(COALESCE(m.actual_started_at,m.scheduled_at)) DESC NULLS LAST, c.title, c.id`, userID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scoring.UserChatStanding
	for rows.Next() {
		var row scoring.UserChatStanding
		var games []string
		if err := rows.Scan(&row.ChatID.Value, &row.ChatTitle, &row.Predictions, &games); err != nil {
			return nil, err
		}
		for _, game := range games {
			row.ActiveGames = append(row.ActiveGames, competition.GameCode(game))
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// UserPredictions returns one person's most recent settled predictions
// across every chat, newest first, as vote-level rows: which team they
// backed and whether they were right. Everything derived from them
// (streaks, form, per-team accuracy, trend) is computed in the domain —
// see scoring.BuildPersonalInsights — so this query stays a plain read.
//
// A vote counts as correct when the winner they backed won.
// That is deliberately the "who wins" question rather than the exact
// scoreline: a person reads a team well or badly regardless of how many
// maps it took, and score_award would conflate the two.
func (r *ScoringRepository) UserPredictions(ctx context.Context, userID common.UserID, limit int) ([]scoring.UserPrediction, error) {
	return r.ScopedUserPredictions(ctx, userID, "", nil, limit)
}

const predictedWinnerTeamSQL = `CASE
	WHEN po.first_score > po.second_score THEN COALESCE(p.first_team_id, mt1.team_id)
	WHEN po.second_score > po.first_score THEN COALESCE(p.second_team_id, mt2.team_id)
END`

const actualWinnerTeamSQL = `CASE
	WHEN m.first_score > m.second_score THEN mt1.team_id
	WHEN m.second_score > m.first_score THEN mt2.team_id
END`

const personalPredictionPicks = `
WITH picks AS (
    SELECT COALESCE(m.actual_started_at, m.scheduled_at) AS played_at,
           g.code AS game,
           p.chat_id AS chat_id, p.id AS poll_id,
           ` + predictedWinnerTeamSQL + ` AS predicted_team_id,
           ` + actualWinnerTeamSQL + ` AS actual_team_id
      FROM prediction_vote v
      JOIN match_poll p ON p.id = v.poll_id
      JOIN poll_option po ON po.poll_id = v.poll_id AND po.option_index = v.option_index
      JOIN esport_match m ON m.id = p.match_id
      JOIN tournament_event e ON e.id = m.event_id
      JOIN game g ON g.id = e.game_id
      LEFT JOIN match_team mt1 ON mt1.match_id = m.id AND mt1.position = 1
      LEFT JOIN match_team mt2 ON mt2.match_id = m.id AND mt2.position = 2
     WHERE v.user_id = $1
       AND ($2::text = '' OR g.code = $2)
       AND ($3::bigint IS NULL OR p.chat_id = $3)
       AND m.status = 'FINISHED'
       AND m.first_score IS NOT NULL
       AND m.second_score IS NOT NULL
)`

func (r *ScoringRepository) ScopedUserPredictions(ctx context.Context, userID common.UserID, game competition.GameCode, chatID *common.ChatID, limit int) ([]scoring.UserPrediction, error) {
	var chatFilter *int64
	if chatID != nil {
		chatFilter = &chatID.Value
	}
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, personalPredictionPicks+`
SELECT p.played_at,
       p.poll_id,
       p.game,
       p.chat_id,
       p.predicted_team_id,
       COALESCE(t.name, ''),
       p.predicted_team_id = p.actual_team_id AS correct
  FROM picks p
  LEFT JOIN team t ON t.id = p.predicted_team_id
 WHERE p.predicted_team_id IS NOT NULL
   AND p.actual_team_id IS NOT NULL
   AND p.played_at IS NOT NULL
 ORDER BY p.played_at DESC, p.poll_id DESC
 LIMIT $4`, userID.Value, string(game), chatFilter, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.UserPrediction
	for rows.Next() {
		var p scoring.UserPrediction
		if err := rows.Scan(&p.PlayedAt, &p.PollID.Value, &p.Game, &p.ChatID.Value, &p.TeamID.Value, &p.TeamName, &p.Correct); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *ScoringRepository) PersonalBestStreak(ctx context.Context, userID common.UserID, game competition.GameCode, chatID *common.ChatID) (int, error) {
	var chatFilter *int64
	if chatID != nil {
		chatFilter = &chatID.Value
	}
	var longest int
	err := executor(ctx, r.pool).QueryRow(ctx, personalPredictionPicks+`,
		islands AS (
		    SELECT predicted_team_id = actual_team_id AS correct,
		           count(*) FILTER (WHERE predicted_team_id <> actual_team_id)
		               OVER (ORDER BY played_at, poll_id ROWS UNBOUNDED PRECEDING) AS streak
		    FROM picks
		    WHERE played_at IS NOT NULL AND predicted_team_id IS NOT NULL AND actual_team_id IS NOT NULL
		)
		SELECT COALESCE(max(n),0)::integer FROM (
		    SELECT count(*) AS n FROM islands WHERE correct GROUP BY streak
		) counts`, userID.Value, string(game), chatFilter).Scan(&longest)
	return longest, err
}

// UserBets returns one person's most recent settled bets — full match
// context plus the predicted and actual scorelines — newest first, at most
// limit of them. chatID narrows the result to one chat when non-nil, or
// every chat they've played in when nil. Unlike UserPredictions, this reads
// the poll option's own scoreline directly (poll_option.first_score/
// second_score) rather than deriving only a winner, since the screen this
// backs shows the exact bet placed, not just whether it read the winner
// right.
func (r *ScoringRepository) UserBets(ctx context.Context, userID common.UserID, chatID *common.ChatID, limit int) ([]scoring.UserBet, error) {
	return r.ScopedUserBets(ctx, userID, chatID, "", "", limit)
}

const userBetTeamsReversed = `p.first_team_id=mt2.team_id AND p.second_team_id=mt1.team_id`
const userBetFirstScore = `CASE WHEN ` + userBetTeamsReversed + ` THEN po.second_score ELSE po.first_score END`
const userBetSecondScore = `CASE WHEN ` + userBetTeamsReversed + ` THEN po.first_score ELSE po.second_score END`

const userBetColumns = `SELECT m.id, COALESCE(m.actual_started_at, m.scheduled_at, m.created_at) AS played_at,
		       c.id, c.title,
		       COALESCE(t1.name, ''), COALESCE(t2.name, ''),
		       ` + userBetFirstScore + `, ` + userBetSecondScore + `,
		       m.first_score, m.second_score,
		       COALESCE(a.points, 0),
		       g.code, e.id, e.name, COALESCE(e.tier, ''), COALESCE(a.kind, ''),
		       COALESCE(ms.revision > 1, false)`

const userBetBase = `
		  FROM prediction_vote v
		  JOIN match_poll p ON p.id = v.poll_id
		  JOIN poll_option po ON po.poll_id = v.poll_id AND po.option_index = v.option_index
		  JOIN esport_match m ON m.id = p.match_id
		  JOIN tournament_event e ON e.id = m.event_id
		  JOIN game g ON g.id = e.game_id` + userBetParticipants

const userBetParticipants = `
		  LEFT JOIN match_team mt1 ON mt1.match_id = m.id AND mt1.position = 1
		  LEFT JOIN match_team mt2 ON mt2.match_id = m.id AND mt2.position = 2`

const userBetDetails = `
		  JOIN telegram_chat c ON c.id = p.chat_id
		  LEFT JOIN team t1 ON t1.id = mt1.team_id
		  LEFT JOIN team t2 ON t2.id = mt2.team_id
		  LEFT JOIN score_award a ON a.poll_id = v.poll_id AND a.user_id = v.user_id
		  LEFT JOIN match_settlement ms ON ms.poll_id = p.id`

const userBetFilters = `
		 WHERE v.user_id = $1
		   AND m.status = 'FINISHED'
		   AND m.first_score IS NOT NULL
		   AND m.second_score IS NOT NULL
		   AND ($2::bigint IS NULL OR p.chat_id = $2)
		   AND ($4::text = '' OR g.code = $4)
		   AND ($5::text = '' OR (sign((` + userBetFirstScore + `) - (` + userBetSecondScore + `)) = sign(m.first_score - m.second_score)) = ($5 = 'correct'))`

func (r *ScoringRepository) ScopedUserBets(ctx context.Context, userID common.UserID, chatID *common.ChatID, game competition.GameCode, result string, limit int) ([]scoring.UserBet, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, userBetColumns+userBetBase+userBetDetails+userBetFilters+` ORDER BY played_at DESC, p.id LIMIT $3`,
		userID.Value, chatValue(chatID), limit, string(game), result)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scoring.UserBet
	for rows.Next() {
		bet, err := scanUserBet(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, bet)
	}
	return out, rows.Err()
}

const userBetPageKey = `COALESCE(m.actual_started_at,m.scheduled_at,m.created_at), m.id, ` + userBetFirstScore + `, ` + userBetSecondScore

func (r *ScoringRepository) UserBetsPage(ctx context.Context, userID common.UserID, chatID *common.ChatID, game competition.GameCode, result string, limit int, after *scoring.UserBetCursor) ([]scoring.UserBet, *scoring.UserBetCursor, error) {
	return r.UserBetsDayPage(ctx, userID, chatID, game, result, limit, after, time.Time{})
}

func (r *ScoringRepository) UserBetsDayPage(ctx context.Context, userID common.UserID, chatID *common.ChatID, game competition.GameCode, result string, limit int, after *scoring.UserBetCursor, day time.Time) ([]scoring.UserBet, *scoring.UserBetCursor, error) {
	if limit <= 0 {
		return nil, nil, nil
	}
	// Carry the selected keys and scores forward so display joins only hydrate the page.
	query := `WITH page AS MATERIALIZED (
		SELECT * FROM (
			SELECT v.poll_id, p.chat_id, m.id AS match_id, m.event_id, g.code AS game_code,
				COALESCE(m.actual_started_at,m.scheduled_at,m.created_at) AS played_at,
				mt1.team_id AS first_team_id, mt2.team_id AS second_team_id,
				` + userBetFirstScore + ` AS predicted_first, ` + userBetSecondScore + ` AS predicted_second,
				m.first_score, m.second_score,
				dense_rank() OVER (
					ORDER BY COALESCE(m.actual_started_at,m.scheduled_at,m.created_at) DESC, m.id DESC,
						(` + userBetFirstScore + `) DESC, (` + userBetSecondScore + `) DESC
				) AS page_rank` + userBetBase + userBetFilters
	args := []any{userID.Value, chatValue(chatID), limit + 1, string(game), result}
	if after != nil {
		query += ` AND (` + userBetPageKey + `) < ($6,$7,$8,$9)`
		args = append(args, after.PlayedAt, after.MatchID.Value, after.PredictedScore.First, after.PredictedScore.Second)
	}
	if !day.IsZero() {
		zone, err := r.progressZone(ctx, chatID, userID)
		if err != nil {
			return nil, nil, err
		}
		y, m, d := day.Date()
		start := time.Date(y, m, d, 0, 0, 0, 0, zone)
		query += fmt.Sprintf(` AND COALESCE(m.actual_started_at,m.scheduled_at,p.closes_at)>=$%d
 AND COALESCE(m.actual_started_at,m.scheduled_at,p.closes_at)<$%d
 AND p.status='CLOSED' AND p.telegram_poll_id IS NOT NULL AND `+matchingPollSides+`
 AND EXISTS(SELECT 1 FROM match_settlement ms WHERE ms.poll_id=p.id)
 AND EXISTS(SELECT 1 FROM telegram_chat c WHERE c.id=p.chat_id AND c.active)`, len(args)+1, len(args)+2)
		args = append(args, start, start.AddDate(0, 0, 1))
	}
	query += `) ranked WHERE page_rank <= $3
	)
	SELECT page.match_id, page.played_at, c.id, c.title, COALESCE(t1.name,''), COALESCE(t2.name,''),
		page.predicted_first, page.predicted_second, page.first_score, page.second_score, COALESCE(a.points,0),
		page.game_code, e.id, e.name, COALESCE(e.tier,''), COALESCE(a.kind,''), COALESCE(ms.revision > 1,false),
		EXISTS (SELECT 1 FROM page lookahead WHERE lookahead.page_rank=$3)
	FROM page
	JOIN telegram_chat c ON c.id=page.chat_id
	JOIN tournament_event e ON e.id=page.event_id
	LEFT JOIN team t1 ON t1.id=page.first_team_id
	LEFT JOIN team t2 ON t2.id=page.second_team_id
	LEFT JOIN score_award a ON a.poll_id=page.poll_id AND a.user_id=$1
	LEFT JOIN match_settlement ms ON ms.poll_id=page.poll_id
	WHERE page.page_rank < $3
	ORDER BY page.page_rank, c.id`
	rows, err := executor(ctx, r.pool).Query(ctx, query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var bets []scoring.UserBet
	var hasMore bool
	for rows.Next() {
		bet, err := scanUserBet(rows, &hasMore)
		if err != nil {
			return nil, nil, err
		}
		bets = append(bets, bet)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if hasMore && len(bets) > 0 {
		last := bets[len(bets)-1]
		return bets, &scoring.UserBetCursor{PlayedAt: last.PlayedAt, MatchID: last.MatchID, PredictedScore: last.PredictedScore}, nil
	}
	return bets, nil, nil
}

func scanUserBet(row pgx.Row, trailing ...any) (scoring.UserBet, error) {
	var b scoring.UserBet
	fields := []any{&b.MatchID.Value, &b.PlayedAt, &b.ChatID.Value, &b.ChatTitle, &b.FirstTeamName, &b.SecondTeamName,
		&b.PredictedScore.First, &b.PredictedScore.Second, &b.ActualScore.First, &b.ActualScore.Second, &b.Points,
		&b.Game, &b.EventID.Value, &b.EventName, &b.EventTier, &b.AwardKind, &b.Recalculated}
	err := row.Scan(append(fields, trailing...)...)
	b.Correct = b.PredictedScore.Outcome() == b.ActualScore.Outcome()
	return b, err
}

// UserBetsForEvent is UserBets narrowed to one chat and one tournament, and
// ordered oldest-first instead of newest-first — a tournament table reads
// naturally match by match in the order they were played, unlike a "recent
// activity" feed.
func (r *ScoringRepository) UserBetsForEvent(ctx context.Context, userID common.UserID, chatID common.ChatID, eventID common.EventID, limit int) ([]scoring.UserBet, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT COALESCE(m.actual_started_at, m.scheduled_at) AS played_at,
		       c.id, c.title,
		       COALESCE(t1.name, ''), COALESCE(t2.name, ''),
		       `+userBetFirstScore+`, `+userBetSecondScore+`,
		       m.first_score, m.second_score,
		       COALESCE(a.points, 0)
		  FROM prediction_vote v
		  JOIN match_poll p ON p.id = v.poll_id
		  JOIN telegram_chat c ON c.id = p.chat_id
		  JOIN poll_option po ON po.poll_id = v.poll_id AND po.option_index = v.option_index
		  JOIN esport_match m ON m.id = p.match_id`+userBetParticipants+`
		  LEFT JOIN team t1 ON t1.id = mt1.team_id
		  LEFT JOIN team t2 ON t2.id = mt2.team_id
		  LEFT JOIN score_award a ON a.poll_id = v.poll_id AND a.user_id = v.user_id
		 WHERE v.user_id = $1
		   AND c.id = $2
		   AND m.event_id = $3
		   AND m.status = 'FINISHED'
		   AND m.first_score IS NOT NULL
		   AND m.second_score IS NOT NULL
		 ORDER BY played_at ASC
		 LIMIT $4`, userID.Value, chatID.Value, eventID.Value, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.UserBet
	for rows.Next() {
		var b scoring.UserBet
		var predictedFirst, predictedSecond, actualFirst, actualSecond int
		if err := rows.Scan(&b.PlayedAt, &b.ChatID.Value, &b.ChatTitle, &b.FirstTeamName, &b.SecondTeamName,
			&predictedFirst, &predictedSecond, &actualFirst, &actualSecond, &b.Points); err != nil {
			return nil, err
		}
		b.PredictedScore = competition.MatchScore{First: predictedFirst, Second: predictedSecond}
		b.ActualScore = competition.MatchScore{First: actualFirst, Second: actualSecond}
		b.Correct = b.PredictedScore.Outcome() == b.ActualScore.Outcome()
		out = append(out, b)
	}
	return out, rows.Err()
}
