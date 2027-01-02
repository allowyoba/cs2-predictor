package postgres

import (
	"context"
	"errors"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

// c is the chat and m the match in both draft creation and refresh.
const effectivePointsMode = `COALESCE((SELECT o.points_mode FROM tournament_event e
 JOIN chat_points_override o ON o.game_id=e.game_id AND o.chat_id=c.id
 WHERE e.id=m.event_id AND (o.event_id=e.id OR o.event_id IS NULL)
 ORDER BY o.event_id NULLS LAST LIMIT 1),c.points_mode)`

func optionalEvent(id common.EventID) *uuid.UUID {
	if id.Value == uuid.Nil {
		return nil
	}
	return &id.Value
}

func (r *ChatRepository) PointsOverrides(ctx context.Context, id common.ChatID, event common.EventID) (map[competition.GameCode]competition.PointsMode, competition.PointsMode, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT g.code,o.event_id IS NOT NULL,o.points_mode FROM chat_points_override o
 JOIN game g ON g.id=o.game_id LEFT JOIN tournament_event e ON e.id=o.event_id
 WHERE o.chat_id=$1 AND (o.event_id IS NULL OR (o.event_id=$2 AND e.game_id=o.game_id))`, id.Value, optionalEvent(event))
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	games := map[competition.GameCode]competition.PointsMode{}
	var selected competition.PointsMode
	for rows.Next() {
		var game competition.GameCode
		var scoped bool
		var mode competition.PointsMode
		if err := rows.Scan(&game, &scoped, &mode); err != nil {
			return nil, "", err
		}
		if scoped {
			selected = mode
		} else {
			games[game] = mode
		}
	}
	return games, selected, rows.Err()
}

func (r *ChatRepository) SetPointsOverride(ctx context.Context, id common.ChatID, game competition.GameCode, event common.EventID, mode competition.PointsMode) (bool, error) {
	if mode != "" && !mode.Valid() {
		return false, errors.New("invalid points override")
	}
	return claimOnce(ctx, executor(ctx, r.pool), `WITH scope AS (
 SELECT c.id AS chat_id,g.id AS game_id,$3::uuid AS event_id FROM telegram_chat c
 JOIN chat_enabled_game eg ON eg.chat_id=c.id JOIN game g ON g.id=eg.game_id
 WHERE c.id=$1 AND c.active AND g.code=$2 AND ($3::uuid IS NULL OR EXISTS(
 SELECT FROM tournament_event e JOIN event_subscription s ON s.event_id=e.id
 WHERE e.id=$3 AND e.game_id=g.id AND s.chat_id=c.id AND s.active
 AND e.status IN ('UPCOMING','RUNNING') AND (e.ends_at IS NULL OR e.ends_at>now())))
 ), removed AS (
 DELETE FROM chat_points_override o USING scope s WHERE $4::text='' AND o.chat_id=s.chat_id
 AND o.game_id=s.game_id AND o.event_id IS NOT DISTINCT FROM s.event_id RETURNING 1
 ), saved AS (
 INSERT INTO chat_points_override(chat_id,game_id,event_id,points_mode)
 SELECT chat_id,game_id,event_id,$4 FROM scope WHERE $4::text<>''
 ON CONFLICT(chat_id,game_id,event_id) DO UPDATE SET points_mode=excluded.points_mode
 WHERE chat_points_override.points_mode<>excluded.points_mode RETURNING 1
 ) SELECT * FROM removed UNION ALL SELECT * FROM saved`, id.Value, game, optionalEvent(event), mode)
}

// Fetch enabled games and editable tournaments together, including inherited rows.
func (r *ChatRepository) PointsScopes(ctx context.Context, id common.ChatID) ([]chat.PointsScope, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `WITH scopes AS (
 SELECT game_id,NULL::uuid event_id,'' AS name FROM chat_enabled_game WHERE chat_id=$1
 UNION ALL
 SELECT e.game_id,e.id,e.name FROM event_subscription s
 JOIN tournament_event e ON e.id=s.event_id
 JOIN chat_enabled_game eg ON eg.chat_id=s.chat_id AND eg.game_id=e.game_id
 WHERE s.chat_id=$1 AND s.active AND e.status IN ('UPCOMING','RUNNING') AND (e.ends_at IS NULL OR e.ends_at>now())
 )
 SELECT g.code,s.event_id,s.name,COALESCE(o.points_mode,'') FROM scopes s
 JOIN game g ON g.id=s.game_id
 LEFT JOIN chat_points_override o ON o.chat_id=$1 AND o.game_id=s.game_id AND o.event_id IS NOT DISTINCT FROM s.event_id
 ORDER BY g.code,s.event_id IS NOT NULL,s.name,s.event_id`, id.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []chat.PointsScope
	for rows.Next() {
		var scope chat.PointsScope
		var event *uuid.UUID
		if err := rows.Scan(&scope.Game, &event, &scope.EventName, &scope.Mode); err != nil {
			return nil, err
		}
		if event != nil {
			scope.EventID.Value = *event
		}
		result = append(result, scope)
	}
	return result, rows.Err()
}
