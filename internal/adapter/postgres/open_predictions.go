package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

const unansweredGroupPolls = openPollJoins + unvotedSubscription + `
 AND p.chat_id<0
 AND EXISTS (SELECT 1 FROM prediction_vote prev JOIN match_poll q ON q.id=prev.poll_id
   WHERE prev.user_id=$1 AND q.chat_id=p.chat_id AND q.status<>'CANCELLED')`

const pendingScope = unansweredGroupPolls + `
 AND ($3::text='' OR e.game_id=(SELECT id FROM game WHERE code=$3))`

const openPredictionGroupsSQL = `SELECT p.chat_id ` + pendingScope + `
 AND ($4::bigint IS NULL OR p.chat_id=$4)
 GROUP BY p.chat_id ORDER BY min(p.closes_at),p.chat_id LIMIT 8`

// No team names, forecasts or voting links are loaded before Telegram verifies access.
func (r *ScoringRepository) PredictionChats(ctx context.Context, user common.UserID, game competition.GameCode, chatID *common.ChatID, now time.Time) ([]common.ChatID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `(`+openPredictionGroupsSQL+`)
 UNION (SELECT p.chat_id `+activePredictionFrom+activePredictionScope+`
 AND ($4::bigint IS NULL OR p.chat_id=$4)
 `+activePredictionOrder+` LIMIT $5)`, user.Value, now, string(game), chatValue(chatID), scoring.ActivePredictionsMax)
	return collectPredictionChats(rows, err)
}

func (r *ScoringRepository) PredictionsForChats(ctx context.Context, user common.UserID, game competition.GameCode, groups []common.ChatID, now time.Time) ([]scoring.ActivePrediction, []scoring.OpenPrediction, error) {
	if len(groups) == 0 {
		return nil, nil, nil
	}
	var active []scoring.ActivePrediction
	var open []scoring.OpenPrediction
	err := readSnapshot(ctx, r.pool, func(ctx context.Context) error {
		var err error
		active, err = r.activePredictions(ctx, user, game, predictionChatIDs(groups), scoring.ActivePredictionsMax)
		if err != nil {
			return err
		}
		open, err = r.OpenPredictions(ctx, user, game, groups, now)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return active, open, nil
}

func (r *ScoringRepository) OpenPredictionGroups(ctx context.Context, user common.UserID, game competition.GameCode, chatID *common.ChatID, now time.Time) ([]common.ChatID, error) {
	return collectPredictionChats(executor(ctx, r.pool).Query(ctx, openPredictionGroupsSQL, user.Value, now, string(game), chatValue(chatID)))
}

func collectPredictionChats(rows pgx.Rows, err error) ([]common.ChatID, error) {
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
	rows, err := executor(ctx, r.pool).Query(ctx, `WITH candidates AS (
 SELECT p.id,p.chat_id,p.first_team_id,p.second_team_id,c.title,`+pollTeamNames+`,
 p.closes_at,p.telegram_message_id,p.topic_id,e.game_id,e.name,m.series_kind,m.series_size,p.points_mode
 `+pendingScope+` AND p.chat_id=ANY($4)
 ORDER BY p.closes_at,p.id LIMIT 12)
 SELECT p.chat_id,p.title,p.first_name,p.second_name,p.closes_at,p.telegram_message_id,p.topic_id,d.code,p.name,p.series_kind,p.series_size,p.points_mode,
 `+previewFields+`
 FROM candidates p JOIN game d ON d.id=p.game_id
 `+previewJoins+`
 ORDER BY p.closes_at,p.id`, user.Value, now, string(game), predictionChatIDs(groups))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (scoring.OpenPrediction, error) {
		var item scoring.OpenPrediction
		var preview pollPreview
		err := row.Scan(&item.ChatID.Value, &item.ChatTitle, &item.First, &item.Second, &item.ClosesAt, &item.MessageID, &item.TopicID, &item.Game, &item.Event, &item.Format.Kind, &item.Format.Size, &item.PointsMode, &preview.market, &preview.model, &preview.prices)
		if err != nil {
			return item, err
		}
		// Unanswered rows already display the order used by the poll.
		item.PollPrices = preview.labels(item.Format, item.ClosesAt)
		return item, nil
	})
}

func predictionChatIDs(groups []common.ChatID) []int64 {
	ids := make([]int64, len(groups))
	for i, id := range groups {
		ids[i] = id.Value
	}
	return ids
}
