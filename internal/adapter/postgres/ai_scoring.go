package postgres

import (
	"context"
	"strconv"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
)

func (r *ScoringRepository) AIComparisons(ctx context.Context, chatID common.ChatID, period scoring.StatsPeriod) (*common.AIStandings, error) {
	return r.aiComparisons(ctx, chatID, period, nil)
}

func (r *ScoringRepository) aiComparisons(ctx context.Context, chatID common.ChatID, period scoring.StatsPeriod, userID *common.UserID) (*common.AIStandings, error) {
	zone, err := r.chatTimezone(ctx, chatID)
	if err != nil {
		return nil, err
	}
	clause, args := periodClause(period, zone)
	args = append([]any{chatID.Value}, args...)
	voteJoin := "v.poll_id=p.id"
	if userID != nil {
		args = append(args, userID.Value)
		voteJoin += " AND v.user_id=$" + strconv.Itoa(len(args))
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT p.id,v.user_id,COALESCE(a.points,0),f.first_score,f.second_score,
 m.first_score,m.second_score,m.series_kind,m.series_size,(t1.team_id=f.first_team_id),p.points_mode
 FROM ai_poll_entry x JOIN match_poll p ON p.id=x.poll_id JOIN ai_prediction f ON f.match_id=x.match_id
 JOIN esport_match m ON m.id=x.match_id
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 LEFT JOIN prediction_vote v ON `+voteJoin+`
 LEFT JOIN score_award a ON a.poll_id=v.poll_id AND a.user_id=v.user_id
 WHERE p.chat_id=$1 AND m.status='FINISHED' AND m.first_score IS NOT NULL AND p.status<>'CANCELLED'
 AND m.series_kind=f.series_kind AND m.series_size=f.series_size
 AND f.predicted_at<COALESCE(m.actual_started_at,m.scheduled_at) AND x.enrolled_at<COALESCE(m.actual_started_at,m.scheduled_at)
 AND ((t1.team_id=f.first_team_id AND t2.team_id=f.second_team_id) OR (t2.team_id=f.first_team_id AND t1.team_id=f.second_team_id))
 AND `+aiOptedIn+clause, args...)
	if err != nil {
		return nil, err
	}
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
	found := map[common.PollID]*common.AIForecast{}
	if len(ids) == 0 {
		return found, nil
	}
	values := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		values[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT p.id,f.model,f.predicted_at,
 CASE WHEN t1.team_id=f.first_team_id THEN f.first_score::text||':'||f.second_score::text ELSE f.second_score::text||':'||f.first_score::text END,
 f.confidence,f.reason,f.reason_en,COALESCE((SELECT array_agg(value ORDER BY position) FROM ai_prediction_evidence e WHERE e.match_id=f.match_id AND e.kind='FACT'),'{}'::text[]),COALESCE((SELECT array_agg(value ORDER BY position) FROM ai_prediction_evidence e WHERE e.match_id=f.match_id AND e.kind='MISSING'),'{}'::text[]) FROM ai_poll_entry x JOIN ai_prediction f ON f.match_id=x.match_id JOIN match_poll p ON p.id=x.poll_id
 JOIN esport_match m ON m.id=x.match_id
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 WHERE p.id=ANY($1) AND p.status<>'CANCELLED' AND m.status NOT IN ('CANCELLED','FORFEIT')
 AND m.series_kind=f.series_kind AND m.series_size=f.series_size
 AND ((t1.team_id=f.first_team_id AND t2.team_id=f.second_team_id) OR (t2.team_id=f.first_team_id AND t1.team_id=f.second_team_id))
 AND f.predicted_at<COALESCE(m.actual_started_at,m.scheduled_at)
 AND (p.status<>'OPEN' OR p.closes_at<=now()) AND `+aiOptedIn, values)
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
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT DISTINCT p.chat_id FROM prediction_vote v JOIN match_poll p ON p.id=v.poll_id
 WHERE v.user_id=$1 AND ($2::bigint IS NULL OR p.chat_id=$2) AND `+aiOptedIn, user.Value, chatValue(period.ChatID))
	if err != nil {
		return nil, err
	}
	var chats []common.ChatID
	for rows.Next() {
		var chat common.ChatID
		if err := rows.Scan(&chat.Value); err != nil {
			rows.Close()
			return nil, err
		}
		chats = append(chats, chat)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	byChat := make(common.AIComparisonsByChat, len(chats))
	for _, chat := range chats {
		comparisons, err := r.aiComparisons(ctx, chat, period, &user)
		if err != nil {
			return nil, err
		}
		if comparison := comparisons.Users[user]; comparison != nil {
			byChat[chat] = comparison
		}
	}
	return byChat, nil
}
func chatValue(id *common.ChatID) any {
	if id == nil {
		return nil
	}
	return id.Value
}
