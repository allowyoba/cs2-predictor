package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func (r *ScoringRepository) AIComparisons(ctx context.Context, chatID common.ChatID, period scoring.StatsPeriod) (*common.AIStandings, error) {
	zone, err := r.chatTimezone(ctx, chatID)
	if err != nil {
		return nil, err
	}
	clause, args := periodClause(period, zone)
	query := aiComparisonSelect + " LEFT JOIN prediction_vote v ON v.poll_id=p.id AND v.voted_at<" + beforeStart + aiComparisonAwards + " AND p.chat_id=$1" + clause
	rows, err := executor(ctx, r.pool).Query(ctx, query, append([]any{chatID.Value}, args...)...)
	if err != nil {
		return nil, err
	}
	groups, err := readAIComparisons(rows)
	if err != nil {
		return nil, err
	}
	if groups[chatID] == nil {
		return &common.AIStandings{Users: map[common.UserID]*common.AIComparison{}}, nil
	}
	return groups[chatID], nil
}

const pollTeamsMatch = `(p.first_team_id IS NULL OR p.second_team_id IS NULL OR
	(p.first_team_id=t1.team_id AND p.second_team_id=t2.team_id) OR
	(p.first_team_id=t2.team_id AND p.second_team_id=t1.team_id))`

// Only fall back to verified provider aliases when the stored pair has changed.
const aiTeamOrder = `(CASE
 WHEN (t1.team_id,t2.team_id)=(f.first_team_id,f.second_team_id) THEN 1
 WHEN (t2.team_id,t1.team_id)=(f.first_team_id,f.second_team_id) THEN -1
 ELSE verified_result_team_order(t1.team_id,t2.team_id,f.first_team_id,f.second_team_id) END)`

const aiPublishedOrder = `(CASE
 WHEN (p.first_team_id,p.second_team_id)=(f.first_team_id,f.second_team_id) THEN 1
 WHEN (p.second_team_id,p.first_team_id)=(f.first_team_id,f.second_team_id) THEN -1
 ELSE verified_result_team_order(p.first_team_id,p.second_team_id,f.first_team_id,f.second_team_id) END)`

const aiPollOrder = `(CASE WHEN p.first_team_id IS NULL OR p.second_team_id IS NULL THEN ` + aiTeamOrder + `
 ELSE ` + aiPublishedOrder + ` END)`

const aiForecastMatchFrom = `
 FROM ai_poll_entry x JOIN match_poll p ON p.id=x.poll_id JOIN ai_prediction f ON f.match_id=x.match_id
 JOIN esport_match m ON m.id=x.match_id
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2`

const aiComparisonFrom = aiForecastMatchFrom + ` LEFT JOIN match_settlement ms ON ms.poll_id=p.id`

// A missing kickoff must not turn a poll deadline into proof of timely AI participation.
const aiDeadline = `CASE WHEN COALESCE(m.actual_started_at,m.scheduled_at) IS NOT NULL
 THEN LEAST(p.closes_at,COALESCE(m.actual_started_at,m.scheduled_at)) END`

const aiTimelyForecast = `p.match_id=x.match_id
 AND f.predicted_at<` + aiDeadline + ` AND x.enrolled_at<` + aiDeadline

const aiSettledForecastEligible = `m.status='FINISHED' AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL AND p.status='CLOSED'
 AND m.series_kind=f.series_kind AND m.series_size=f.series_size
 AND ` + aiTimelyForecast + `
 AND ` + aiTeamOrder + `<>0
 AND ` + aiPollOrder + `<>0 AND ` + aiOptedIn

const aiComparisonEligible = aiSettledForecastEligible + `
 AND NOT COALESCE(ms.needs_vote_recount,false)
 AND NOT EXISTS (SELECT 1 FROM early_telegram_vote v WHERE v.telegram_poll_id=p.telegram_poll_id)
 AND (ms.poll_id IS NOT NULL OR NOT EXISTS (SELECT 1 FROM pending_match_settlement pending WHERE pending.match_id=m.id))`

const aiComparisonSelect = `SELECT p.chat_id,p.id,v.user_id,COALESCE(a.points,0),f.first_score,f.second_score,
 m.first_score,m.second_score,m.series_kind,m.series_size,` + aiTeamOrder + `=1,p.points_mode` + aiComparisonFrom

const aiComparisonAwards = ` LEFT JOIN score_award a ON a.poll_id=v.poll_id AND a.user_id=v.user_id
 WHERE ` + aiComparisonEligible

func readAIComparisons(rows pgx.Rows) (map[common.ChatID]*common.AIStandings, error) {
	defer rows.Close()
	groups := map[common.ChatID]*common.AIStandings{}
	seen := map[uuid.UUID]bool{}
	for rows.Next() {
		var chatID common.ChatID
		var poll uuid.UUID
		var user *int64
		var human int
		var predicted, actual competition.MatchScore
		var format competition.SeriesFormat
		var aligned bool
		var mode competition.PointsMode
		if err := rows.Scan(&chatID.Value, &poll, &user, &human, &predicted.First, &predicted.Second, &actual.First, &actual.Second, &format.Kind, &format.Size, &aligned, &mode); err != nil {
			return nil, err
		}
		if !aligned {
			predicted.First, predicted.Second = predicted.Second, predicted.First
		}
		points, kind, _ := scoring.CalculateWithMode(predicted, actual, format, mode)
		if groups[chatID] == nil {
			groups[chatID] = &common.AIStandings{Users: map[common.UserID]*common.AIComparison{}}
		}
		summary, comparisons := &groups[chatID].Summary, groups[chatID].Users
		if !seen[poll] {
			seen[poll] = true
			summary.Points += points
			summary.Predictions++
			if kind == scoring.AwardExactScore || kind == scoring.AwardOutcome {
				summary.Correct++
			}
			if kind == scoring.AwardExactScore {
				summary.Exact++
			}
		}
		if user != nil {
			id := common.UserID{Value: *user}
			if comparisons[id] == nil {
				comparisons[id] = &common.AIComparison{}
			}
			comparisons[id].Delta += human - points
			comparisons[id].Common++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, group := range groups {
		summary := group.Summary
		for _, c := range group.Users {
			c.Points = summary.Points
			c.Exact = summary.Exact
			c.Correct = summary.Correct
			c.Predictions = summary.Predictions
		}
	}
	return groups, nil
}
func (r *ScoringRepository) AIForecast(ctx context.Context, id common.PollID) (*common.AIForecast, error) {
	found, err := r.AIForecasts(ctx, []common.PollID{id})
	if err != nil {
		return nil, err
	}
	return found[id], nil
}
func (r *ScoringRepository) AIForecasts(ctx context.Context, ids []common.PollID) (map[common.PollID]*common.AIForecast, error) {
	return r.aiForecasts(ctx, ids, false)
}

func (r *ScoringRepository) AIForecastForPollOrder(ctx context.Context, id common.PollID) (*common.AIForecast, error) {
	found, err := r.aiForecasts(ctx, []common.PollID{id}, true)
	return found[id], err
}

func (r *ScoringRepository) aiForecasts(ctx context.Context, ids []common.PollID, pollOrder bool) (map[common.PollID]*common.AIForecast, error) {
	found := map[common.PollID]*common.AIForecast{}
	if len(ids) == 0 {
		return found, nil
	}
	values := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT p.id,f.model,f.predicted_at,
 CASE WHEN (CASE WHEN $2 THEN `+aiPollOrder+` ELSE `+aiTeamOrder+` END)=1 THEN f.first_score::text||':'||f.second_score::text ELSE f.second_score::text||':'||f.first_score::text END,
 f.confidence,f.reason,f.reason_en,COALESCE((SELECT array_agg(value ORDER BY position) FROM ai_prediction_evidence e WHERE e.match_id=f.match_id AND e.kind='FACT'),'{}'::text[]),COALESCE((SELECT array_agg(value ORDER BY position) FROM ai_prediction_evidence e WHERE e.match_id=f.match_id AND e.kind='MISSING'),'{}'::text[]) FROM ai_poll_entry x JOIN ai_prediction f ON f.match_id=x.match_id JOIN match_poll p ON p.id=x.poll_id
 JOIN esport_match m ON m.id=x.match_id
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 WHERE p.id=ANY($1) AND p.status='CLOSED' AND m.status NOT IN ('CANCELLED','FORFEIT')
 AND m.series_kind=f.series_kind AND m.series_size=f.series_size
 AND `+aiTeamOrder+`<>0
 AND `+aiTimelyForecast+`
 AND `+aiPollOrder+`<>0 AND `+aiOptedIn, values, pollOrder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id common.PollID
		var f common.AIForecast
		if err := rows.Scan(&id.Value, &f.Model, &f.PredictedAt, &f.Score, &f.Confidence, &f.Reason, &f.ReasonEN, &f.Facts, &f.Missing); err != nil {
			return nil, err
		}
		found[id] = &f
	}
	return found, rows.Err()
}

func (r *ScoringRepository) UserAIComparison(ctx context.Context, user common.UserID, period scoring.StatsPeriod) (*common.AIComparison, error) {
	comparisons, err := r.UserAIComparisonsByChat(ctx, user, period)
	return comparisons.Total(), err
}

func (r *ScoringRepository) UserAIComparisonsByChat(ctx context.Context, user common.UserID, period scoring.StatsPeriod) (common.AIComparisonsByChat, error) {
	// Keep every AI entry in participating chats, including polls the player skipped.
	filters := period
	windowed := period.Kind == scoring.PeriodYear || period.Kind == scoring.PeriodMonth || period.Kind == scoring.PeriodDay
	if windowed {
		filters.Kind = scoring.PeriodAllTime
	}
	clause, extra := periodClause(filters, time.UTC)
	args := append([]any{user.Value}, extra...)
	audience := ` JOIN (SELECT DISTINCT mp.chat_id FROM prediction_vote pv JOIN match_poll mp ON mp.id=pv.poll_id WHERE pv.user_id=$1) audience ON audience.chat_id=p.chat_id `
	if period.ChatID != nil && !windowed {
		args = append(args, period.ChatID.Value)
		clause += fmt.Sprintf(" AND p.chat_id=$%d", len(args))
	}
	if windowed {
		windows, err := r.aiChatWindows(ctx, user, period)
		if err != nil {
			return nil, err
		}
		if len(windows.ids) == 0 {
			return common.AIComparisonsByChat{}, nil
		}
		n := len(args)
		audience = fmt.Sprintf(` JOIN unnest($%d::bigint[],$%d::timestamptz[],$%d::timestamptz[]) AS w(id,lo,hi)
 ON w.id=p.chat_id AND COALESCE(m.actual_started_at,m.scheduled_at)>=w.lo AND COALESCE(m.actual_started_at,m.scheduled_at)<w.hi `, n+1, n+2, n+3)
		args = append(args, windows.ids, windows.starts, windows.ends)
	}
	query := aiComparisonSelect + audience + " LEFT JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id=$1 AND v.voted_at<" + beforeStart + aiComparisonAwards + clause
	rows, err := executor(ctx, r.pool).Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	groups, err := readAIComparisons(rows)
	if err != nil {
		return nil, err
	}
	out := common.AIComparisonsByChat{}
	for id, g := range groups {
		if comparison := g.Users[user]; comparison != nil {
			out[id] = comparison
		}
	}
	return out, nil
}

type aiWindows struct {
	ids          []int64
	starts, ends []time.Time
}

func (r *ScoringRepository) aiChatWindows(ctx context.Context, user common.UserID, period scoring.StatsPeriod) (aiWindows, error) {
	var windows aiWindows
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT DISTINCT c.id,c.timezone FROM prediction_vote v
 JOIN match_poll p ON p.id=v.poll_id JOIN telegram_chat c ON c.id=p.chat_id
 WHERE v.user_id=$1 AND ($2::bigint IS NULL OR c.id=$2)`, user.Value, chatValue(period.ChatID))
	if err != nil {
		return windows, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var zone string
		if err := rows.Scan(&id, &zone); err != nil {
			return windows, err
		}
		start, end := periodWindow(period, chat.ZoneOrDefault(zone))
		windows.ids = append(windows.ids, id)
		windows.starts = append(windows.starts, start)
		windows.ends = append(windows.ends, end)
	}
	return windows, rows.Err()
}

func chatValue(id *common.ChatID) any {
	if id == nil {
		return nil
	}
	return id.Value
}
