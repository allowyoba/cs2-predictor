package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// ScoringRepository implements scoring.Repository, including
// timezone-aware leaderboard period boundaries (see periodClause).
type ScoringRepository struct {
	pool *pgxpool.Pool
}

func NewScoringRepository(pool *pgxpool.Pool) *ScoringRepository {
	return &ScoringRepository{pool: pool}
}

// scanStatsMonths reads the shared "DISTINCT year, month" row shape used by
// both AvailableMonths and AvailableUserMonths.
func scanStatsMonths(rows pgx.Rows) ([]scoring.StatsMonth, error) {
	defer rows.Close()
	var out []scoring.StatsMonth
	for rows.Next() {
		var year, month int
		if err := rows.Scan(&year, &month); err != nil {
			return nil, err
		}
		out = append(out, scoring.StatsMonth{Year: year, Month: time.Month(month)})
	}
	return out, rows.Err()
}

func (r *ScoringRepository) AvailableMonths(ctx context.Context, chatID common.ChatID) ([]scoring.StatsMonth, error) {
	zone, err := r.chatTimezone(ctx, chatID)
	if err != nil {
		return nil, err
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT DISTINCT
		       EXTRACT(YEAR FROM timezone($2, COALESCE(m.actual_started_at, m.scheduled_at)))::int AS year,
		       EXTRACT(MONTH FROM timezone($2, COALESCE(m.actual_started_at, m.scheduled_at)))::int AS month
		  FROM prediction_vote v
		  JOIN match_poll p ON p.id = v.poll_id
		  JOIN esport_match m ON m.id = p.match_id
		 WHERE p.chat_id = $1
		   AND m.status = 'FINISHED'
		   AND COALESCE(m.actual_started_at, m.scheduled_at) IS NOT NULL
		 ORDER BY year DESC, month DESC`, chatID.Value, zone.String())
	if err != nil {
		return nil, err
	}
	return scanStatsMonths(rows)
}

// AvailableUserMonths returns months in which the user cast at least one vote
// on a finished match in any group chat. Each vote is bucketed using that
// chat's own timezone, so cross-chat personal statistics stay consistent with
// the period users see inside each group.
func (r *ScoringRepository) AvailableUserMonths(ctx context.Context, userID common.UserID) ([]scoring.StatsMonth, error) {
	return r.AvailableUserMonthsForPeriod(ctx, userID, scoring.AllTime())
}

func (r *ScoringRepository) AvailableUserMonthsForPeriod(ctx context.Context, userID common.UserID, period scoring.StatsPeriod) ([]scoring.StatsMonth, error) {
	clause, extraArgs := userPeriodClause(period)
	args := append([]any{userID.Value}, extraArgs...)
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT DISTINCT
		       EXTRACT(YEAR FROM timezone(c.timezone, COALESCE(m.actual_started_at, m.scheduled_at)))::int AS year,
		       EXTRACT(MONTH FROM timezone(c.timezone, COALESCE(m.actual_started_at, m.scheduled_at)))::int AS month
		  FROM prediction_vote v
		  JOIN match_poll p ON p.id = v.poll_id
		  JOIN telegram_chat c ON c.id = p.chat_id
		  JOIN esport_match m ON m.id = p.match_id
		 WHERE v.user_id = $1
		   AND m.status = 'FINISHED'
		   AND COALESCE(m.actual_started_at, m.scheduled_at) IS NOT NULL`+clause+`
		 ORDER BY year DESC, month DESC`, args...)
	if err != nil {
		return nil, err
	}
	return scanStatsMonths(rows)
}

func (r *ScoringRepository) AvailableEventIDs(ctx context.Context, chatID common.ChatID) ([]common.EventID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT m.event_id
		  FROM prediction_vote v
		  JOIN match_poll p ON p.id = v.poll_id
		  JOIN esport_match m ON m.id = p.match_id
		 WHERE p.chat_id = $1
		   AND m.status = 'FINISHED'
		 GROUP BY m.event_id
		 ORDER BY MAX(COALESCE(m.actual_started_at, m.scheduled_at)) DESC NULLS LAST, m.event_id`, chatID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []common.EventID
	for rows.Next() {
		var id common.EventID
		if err := rows.Scan(&id.Value); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (r *ScoringRepository) chatTimezone(ctx context.Context, chatID common.ChatID) (*time.Location, error) {
	var tz string
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT timezone FROM telegram_chat WHERE id = $1`, chatID.Value).Scan(&tz)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return chat.ZoneOrDefault(tz), nil
}

func (r *ScoringRepository) periodTimezone(ctx context.Context, chatID common.ChatID, period scoring.StatsPeriod) (*time.Location, error) {
	switch period.Kind {
	case scoring.PeriodYear, scoring.PeriodMonth, scoring.PeriodDay:
		return r.chatTimezone(ctx, chatID)
	default:
		return time.UTC, nil
	}
}

// periodClause returns the extra SQL predicate and its args for a
// StatsPeriod: date-range periods are anchored to local midnight in the
// chat's own timezone, then compared against
// COALESCE(actual_started_at, scheduled_at).
func periodClause(period scoring.StatsPeriod, zone *time.Location) (string, []any) {
	// $1 is always the chat (or user) the caller filters by, so this
	// clause's own arguments start at $2 and are numbered as they are
	// appended — a game filter on top of a date range needs $4, and
	// hardcoding the numbers is how that silently breaks.
	var args []any
	next := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args)+1)
	}
	var clause string
	switch period.Kind {
	case scoring.PeriodEvent:
		clause = " AND m.event_id = " + next(period.EventID.Value)
	case scoring.PeriodYear, scoring.PeriodMonth, scoring.PeriodDay:
		from, until := periodWindow(period, zone)
		clause = betweenClause(from, until, next)
	}
	if period.MajorFinal {
		clause += " AND EXISTS (SELECT 1 FROM event_stage es WHERE es.id=m.stage_id AND es.event_id=m.event_id AND " + majorFinalStages + ")"
	}
	return clause + gameClause(period.Game, next) + teamClause(period.TeamIDs, next) + followClause(period, next), args
}

// EXISTS counts a match once even when both teams are followed.
func teamClause(teams []common.TeamID, next func(any) string) string {
	if teams == nil {
		return ""
	}
	const prefix = " AND EXISTS (SELECT 1 FROM match_team mt WHERE mt.match_id = m.id AND mt.team_id = "
	if len(teams) == 1 {
		return prefix + next(teams[0].Value) + ")"
	}
	ids := make([]uuid.UUID, len(teams))
	for i, team := range teams {
		ids[i] = team.Value
	}
	return prefix + "ANY(" + next(ids) + "::uuid[]))"
}

// betweenClause bounds a period by when its matches were played.
func betweenClause(from, until time.Time, next func(any) string) string {
	return " AND COALESCE(m.actual_started_at, m.scheduled_at) >= " + next(from.In(time.UTC)) +
		" AND COALESCE(m.actual_started_at, m.scheduled_at) < " + next(until.In(time.UTC))
}

// gameClause narrows a period to one game — an empty code means all of
// them, which is every figure this bot showed before the split existed.
func gameClause(game competition.GameCode, next func(any) string) string {
	if game == "" {
		return ""
	}
	return ` AND EXISTS (SELECT 1 FROM tournament_event pe JOIN game pg ON pg.id = pe.game_id
	                      WHERE pe.id = m.event_id AND pg.code = ` + next(string(game)) + `)`
}

// scoringAggregateSelect is the aggregation column list shared by
// userStatsQuery (user-scoped) and, in spirit, leaderboardWinsSelect
// (chat-scoped, with the tournament-win count folded in) — kept as one
// fragment so a column fix/addition only needs to happen once.
const scoringAggregateSelect = `
	SELECT u.id, COALESCE(NULLIF(u.nickname, ''), u.display_name) AS display_name,
	       COALESCE(SUM(a.points), 0) AS points,
	       COUNT(a.poll_id) FILTER (WHERE a.kind = 'EXACT_SCORE') AS exact_count,
	       COUNT(a.poll_id) FILTER (WHERE a.kind IN ('EXACT_SCORE','OUTCOME')) AS correct_count,
	       COUNT(DISTINCT v.poll_id) AS prediction_count,
	       COUNT(DISTINCT m.event_id) AS tournament_count`

// Do not mix an updated vote with the award from its previous revision.
const excludeRecounts = ` AND NOT EXISTS (SELECT 1 FROM match_settlement recount WHERE recount.poll_id=p.id AND recount.needs_vote_recount)`

// Scope votes once, then aggregate without ranking every tournament again.
const leaderboardWinsQuery = `
	WITH scoped AS (
		SELECT v.poll_id, v.user_id, m.event_id, a.points, a.kind
		  FROM prediction_vote v
		  JOIN match_poll p ON p.id = v.poll_id
		  JOIN esport_match m ON m.id = p.match_id
		  LEFT JOIN score_award a ON a.poll_id = v.poll_id AND a.user_id = v.user_id
		 WHERE p.chat_id = $1 AND m.status = 'FINISHED'`

const leaderboardTiebreak = `COALESCE((SELECT exact_tiebreak FROM event_chat_completion WHERE chat_id=$1 AND event_id=$%d),
	                (SELECT exact_tiebreak FROM telegram_chat WHERE id=$1), false)`

const leaderboardWinsSelect = `
	)
	SELECT u.id, COALESCE(NULLIF(u.nickname, ''), u.display_name),
	       COALESCE(SUM(scoped.points), 0) AS points,
	       COUNT(scoped.poll_id) FILTER (WHERE scoped.kind = 'EXACT_SCORE') AS exact_count,
	       COUNT(scoped.poll_id) FILTER (WHERE scoped.kind IN ('EXACT_SCORE','OUTCOME')) AS correct_count,
	       COUNT(DISTINCT scoped.poll_id) AS prediction_count,
	       COUNT(DISTINCT scoped.event_id) AS tournament_count,
	       ` + leaderboardTiebreak + `
	  FROM scoped
	  JOIN telegram_user u ON u.id = scoped.user_id`

func (r *ScoringRepository) Leaderboard(ctx context.Context, chatID common.ChatID, period scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	return r.leaderboard(ctx, chatID, period, true)
}

func (r *ScoringRepository) SettlementRanks(ctx context.Context, chatID common.ChatID, period scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	return r.leaderboard(ctx, chatID, period, false)
}

func leaderboardVisibility(majorFinal, details bool) string {
	var clause string
	if majorFinal {
		clause = " AND p.status <> 'CANCELLED' AND EXISTS (SELECT 1 FROM match_settlement ms WHERE ms.poll_id=p.id)"
	}
	if details {
		clause += excludeRecounts
	}
	return clause
}

func (r *ScoringRepository) leaderboard(ctx context.Context, chatID common.ChatID, period scoring.StatsPeriod, details bool) ([]scoring.UserStanding, error) {
	zone, err := r.periodTimezone(ctx, chatID, period)
	if err != nil {
		return nil, err
	}
	clause, extraArgs := periodClause(period, zone)
	args := append([]any{chatID.Value}, extraArgs...)
	args = append(args, period.EventID.Value)
	visible := leaderboardVisibility(period.MajorFinal, details)
	selectBoard := fmt.Sprintf(leaderboardWinsSelect, len(args))
	args = append(args, scoring.LeaderboardMaxParticipants)
	limitPlaceholder := fmt.Sprintf("$%d", len(args))

	// ORDER BY mirrors scoring.DenseRank's own tie-break exactly, so a
	// capped result still keeps the true top LeaderboardMaxParticipants
	// participants (and in the same relative order DenseRank would produce)
	// rather than an arbitrary DB-order-dependent subset.
	rows, err := executor(ctx, r.pool).Query(ctx, leaderboardWinsQuery+visible+clause+selectBoard+`
		 GROUP BY u.id, u.display_name
		 ORDER BY points DESC, exact_count DESC, prediction_count DESC, u.id ASC
		 LIMIT `+limitPlaceholder, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.UserStanding
	for rows.Next() {
		var s scoring.UserStanding
		var userVal int64
		if err := rows.Scan(&userVal, &s.DisplayName, &s.Points, &s.ExactPredictions, &s.CorrectPredictions,
			&s.Predictions, &s.Tournaments, &s.ExactTiebreak); err != nil {
			return nil, err
		}
		s.UserID = common.UserID{Value: userVal}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if period.MajorFinal || !details {
		return scoring.DenseRank(out), nil
	}
	medals, err := r.periodMedals(ctx, "em.chat_id", args[:len(args)-2], clause)
	if err != nil {
		return nil, err
	}
	for i := range out {
		mc := medals[out[i].UserID]
		out[i].GoldMedals, out[i].SilverMedals, out[i].BronzeMedals = mc.Gold, mc.Silver, mc.Bronze
	}
	comparisons, err := r.AIComparisons(ctx, chatID, period)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].AI = comparisons.Users[out[i].UserID]
		if out[i].AI == nil && comparisons.Summary.Predictions > 0 {
			copy := comparisons.Summary
			out[i].AI = &copy
		}
	}
	return scoring.DenseRank(out), nil
}

// PointsProgression returns every settled prediction's contribution to the
// chat's rating within period, oldest first — the raw material a rating
// chart cumulates client-side per participant. Reuses periodClause exactly
// as Leaderboard does, so a chart and its leaderboard are always scoped
// identically.
func (r *ScoringRepository) PointsProgression(ctx context.Context, chatID common.ChatID, period scoring.StatsPeriod) ([]scoring.ProgressionPoint, error) {
	zone, err := r.periodTimezone(ctx, chatID, period)
	if err != nil {
		return nil, err
	}
	clause, extraArgs := periodClause(period, zone)
	args := append([]any{chatID.Value}, extraArgs...)
	args = append(args, period.EventID.Value)
	tiebreak := fmt.Sprintf(leaderboardTiebreak, len(args))
	args = append(args, scoring.ProgressionMaxRows)
	limitPlaceholder := fmt.Sprintf("$%d", len(args))

	// The inner query takes the most recent ProgressionMaxRows points within
	// period (newest first, so a cap never silently drops recent activity
	// in favor of ancient history); the outer ORDER BY restores the
	// oldest-first order the chart needs to draw a time series.
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT * FROM (
			SELECT v.user_id, COALESCE(NULLIF(u.nickname, ''), u.display_name) AS display_name,
			       COALESCE(m.actual_started_at, m.scheduled_at) AS played_at,
			       COALESCE(a.points, 0) AS points, COALESCE(a.kind='EXACT_SCORE', false), `+tiebreak+`
			  FROM prediction_vote v
			  JOIN match_poll p ON p.id = v.poll_id
			  JOIN esport_match m ON m.id = p.match_id
			  JOIN telegram_user u ON u.id = v.user_id
			  LEFT JOIN score_award a ON a.poll_id = v.poll_id AND a.user_id = v.user_id
			 WHERE p.chat_id = $1 AND m.status = 'FINISHED' AND m.first_score IS NOT NULL`+clause+`
			 ORDER BY played_at DESC
			 LIMIT `+limitPlaceholder+`
		) capped
		 ORDER BY played_at ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []scoring.ProgressionPoint
	for rows.Next() {
		var p scoring.ProgressionPoint
		var userVal int64
		if err := rows.Scan(&userVal, &p.DisplayName, &p.PlayedAt, &p.Points, &p.Exact, &p.ExactTiebreak); err != nil {
			return nil, err
		}
		p.UserID = common.UserID{Value: userVal}
		out = append(out, p)
	}
	return out, rows.Err()
}

func followClause(period scoring.StatsPeriod, next func(any) string) string {
	if period.FollowID == "" {
		return ""
	}
	kind, id := next(period.FollowKind), next(period.FollowID)
	return " AND EXISTS (SELECT 1 FROM target_follow_match fm JOIN target_subscription fs ON fs.id=fm.subscription_id WHERE fm.match_id=m.id AND fs.chat_id=p.chat_id AND ((" + kind + "='TEAM' AND fs.team_id=" + id + "::uuid) OR (" + kind + "='PLAYER' AND fs.player_id=" + id + "::uuid)))"
}

func periodWindow(period scoring.StatsPeriod, zone *time.Location) (time.Time, time.Time) {
	switch period.Kind {
	case scoring.PeriodYear:
		from := time.Date(period.Year, time.January, 1, 0, 0, 0, 0, zone)
		months := 12
		if period.Through >= time.January && period.Through <= time.December {
			months = int(period.Through)
		}
		return from, from.AddDate(0, months, 0)
	case scoring.PeriodMonth:
		from := time.Date(period.Year, period.Month, 1, 0, 0, 0, 0, zone)
		return from, from.AddDate(0, 1, 0)
	case scoring.PeriodDay:
		from := time.Date(period.Day.Year(), period.Day.Month(), period.Day.Day(), 0, 0, 0, 0, zone)
		return from, from.AddDate(0, 0, 1)
	}
	return time.Time{}, time.Time{}
}
