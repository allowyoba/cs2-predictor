package postgres

import (
	"context"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

const pendingScope = openPollJoins + unvotedSubscription + `
 AND p.chat_id<0
 AND ($3::text='' OR e.game_id=(SELECT id FROM game WHERE code=$3))
 AND EXISTS (SELECT 1 FROM prediction_vote prev JOIN match_poll q ON q.id=prev.poll_id
   WHERE prev.user_id=$1 AND q.chat_id=p.chat_id AND q.status<>'CANCELLED')`

// Only return candidate IDs until live membership is verified.
func (r *ScoringRepository) OpenPredictionGroups(ctx context.Context, user common.UserID, game competition.GameCode, chatID *common.ChatID, now time.Time) ([]common.ChatID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT p.chat_id `+pendingScope+`
 AND ($4::bigint IS NULL OR p.chat_id=$4)
 GROUP BY p.chat_id ORDER BY min(p.closes_at),p.chat_id LIMIT 8`, user.Value, now, string(game), chatValue(chatID))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (common.ChatID, error) {
		var id common.ChatID
		err := row.Scan(&id.Value)
		return id, err
	})
}

// Re-evaluate the deadline, vote and subscription after the Telegram round trip.
func (r *ScoringRepository) OpenPredictions(ctx context.Context, user common.UserID, game competition.GameCode, groups []common.ChatID, now time.Time) ([]scoring.OpenPrediction, error) {
	if len(groups) == 0 {
		return nil, nil
	}
	ids := make([]int64, len(groups))
	for i, id := range groups {
		ids[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `WITH candidates AS (
 SELECT p.id,p.chat_id,c.title,
 CASE WHEN p.first_team_id=mt2.team_id THEN t2.name ELSE t1.name END AS first_name,
 CASE WHEN p.first_team_id=mt2.team_id THEN t1.name ELSE t2.name END AS second_name,
 p.closes_at,p.telegram_message_id,p.topic_id,e.game_id,e.name,m.series_kind,m.series_size,p.points_mode
 `+pendingScope+` AND p.chat_id=ANY($4)
 ORDER BY p.closes_at,p.id LIMIT 12)
 SELECT x.chat_id,x.title,x.first_name,x.second_name,x.closes_at,x.telegram_message_id,x.topic_id,d.code,x.name,x.series_kind,x.series_size,x.points_mode
 FROM candidates x JOIN game d ON d.id=x.game_id ORDER BY x.closes_at,x.id`, user.Value, now, string(game), ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoring.OpenPrediction, error) {
		var item scoring.OpenPrediction
		err := row.Scan(&item.ChatID.Value, &item.ChatTitle, &item.First, &item.Second, &item.ClosesAt, &item.MessageID, &item.TopicID, &item.Game, &item.Event, &item.Format.Kind, &item.Format.Size, &item.PointsMode)
		return item, err
	})
}
