package postgres

import (
	"context"
	"strconv"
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
	query, args := aiComparisonQuery(chatID, period, zone, nil)
	rows, err := executor(ctx, r.pool).Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return readAIComparisons(rows)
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

const aiTimelyForecast = `p.match_id=x.match_id
 AND f.predicted_at<p.closes_at AND x.enrolled_at<p.closes_at
 AND f.predicted_at<COALESCE(m.actual_started_at,m.scheduled_at)
 AND x.enrolled_at<COALESCE(m.actual_started_at,m.scheduled_at)`

const aiSettledForecastEligible = `m.status='FINISHED' AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL AND p.status='CLOSED'
 AND m.series_kind=f.series_kind AND m.series_size=f.series_size
 AND ` + aiTimelyForecast + `
 AND ` + aiTeamOrder + `<>0
 AND ` + aiPollOrder + `<>0 AND ` + aiOptedIn

const aiComparisonEligible = aiSettledForecastEligible + `
 AND NOT COALESCE(ms.needs_vote_recount,false)
 AND NOT EXISTS (SELECT 1 FROM early_telegram_vote v WHERE v.telegram_poll_id=p.telegram_poll_id)
 AND (ms.poll_id IS NOT NULL OR NOT EXISTS (SELECT 1 FROM pending_match_settlement pending WHERE pending.match_id=m.id))`

func aiComparisonQuery(chatID common.ChatID, period scoring.StatsPeriod, zone *time.Location, userID *common.UserID) (string, []any) {
	clause, args := periodClause(period, zone)
	args = append([]any{chatID.Value}, args...)
	voteJoin := "v.poll_id=p.id AND v.voted_at<" + beforeStart
	if userID != nil {
		args = append(args, userID.Value)
		voteJoin += " AND v.user_id=$" + strconv.Itoa(len(args))
	}
	return `SELECT p.id,v.user_id,COALESCE(a.points,0),f.first_score,f.second_score,
 m.first_score,m.second_score,m.series_kind,m.series_size,` + aiTeamOrder + `=1,p.points_mode` + aiComparisonFrom + `
 LEFT JOIN prediction_vote v ON ` + voteJoin + `
 LEFT JOIN score_award a ON a.poll_id=v.poll_id AND a.user_id=v.user_id
 WHERE p.chat_id=$1 AND ` + aiComparisonEligible + clause, args
}

func readAIComparisons(rows pgx.Rows) (*common.AIStandings, error) {
	defer rows.Close()
	comparisons := map[common.UserID]*common.AIComparison{}
	summary := common.AIComparison{}
	seen := map[uuid.UUID]bool{}
	for rows.Next() {
		var poll uuid.UUID
		var user *int64
		var human int
		var predicted, actual competition.MatchScore
		var format competition.SeriesFormat
		var aligned bool
		var mode competition.PointsMode
		if err := rows.Scan(&poll, &user, &human, &predicted.First, &predicted.Second, &actual.First, &actual.Second, &format.Kind, &format.Size, &aligned, &mode); err != nil {
			return nil, err
		}
		if !aligned {
			predicted.First, predicted.Second = predicted.Second, predicted.First
		}
		points, kind, _ := scoring.CalculateWithMode(predicted, actual, format, mode)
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
	for _, c := range comparisons {
		c.Points = summary.Points
		c.Exact = summary.Exact
		c.Correct = summary.Correct
		c.Predictions = summary.Predictions
	}
	return &common.AIStandings{Summary: summary, Users: comparisons}, nil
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
	ex := executor(ctx, r.pool)
	rows, err := ex.Query(ctx, `SELECT DISTINCT p.chat_id, c.timezone`+aiComparisonFrom+`
 JOIN prediction_vote v ON v.poll_id=p.id AND v.user_id=$1 AND v.voted_at<`+beforeStart+`
 JOIN telegram_chat c ON c.id=p.chat_id
 WHERE ($2::bigint IS NULL OR p.chat_id=$2) AND `+aiComparisonEligible, user.Value, chatValue(period.ChatID))
	if err != nil {
		return nil, err
	}
	var chats []common.ChatID
	batch := &pgx.Batch{}
	for rows.Next() {
		var chatID common.ChatID
		var zone string
		if err := rows.Scan(&chatID.Value, &zone); err != nil {
			rows.Close()
			return nil, err
		}
		chats = append(chats, chatID)
		query, args := aiComparisonQuery(chatID, period, chat.ZoneOrDefault(zone), &user)
		batch.Queue(query, args...)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	byChat := make(common.AIComparisonsByChat, len(chats))
	if len(chats) == 0 {
		return byChat, nil
	}
	results := ex.SendBatch(ctx, batch)
	defer func() { _ = results.Close() }()
	for _, chatID := range chats {
		rows, err := results.Query()
		if err != nil {
			return nil, err
		}
		comparisons, err := readAIComparisons(rows)
		if err != nil {
			return nil, err
		}
		if comparison := comparisons.Users[user]; comparison != nil {
			byChat[chatID] = comparison
		}
	}
	if err := results.Close(); err != nil {
		return nil, err
	}
	return byChat, nil
}
func chatValue(id *common.ChatID) any {
	if id == nil {
		return nil
	}
	return id.Value
}
