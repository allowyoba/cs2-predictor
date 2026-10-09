package postgres

import (
	"context"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

func (r *TargetSubscriptionRepository) CandidateEventIDs(ctx context.Context) ([]common.EventID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT DISTINCT e.id FROM tournament_event e
 JOIN chat_enabled_game g ON g.game_id=e.game_id
 JOIN telegram_chat c ON c.id=g.chat_id AND c.active
 JOIN target_subscription s ON s.chat_id=c.id AND s.active
 WHERE e.status IN ('UPCOMING','RUNNING')
 AND (EXISTS (SELECT 1 FROM team t WHERE s.kind='TEAM' AND t.id::text=s.target_id AND t.game_id=e.game_id)
 OR EXISTS (SELECT 1 FROM player p WHERE s.kind='PLAYER' AND p.id::text=s.target_id AND p.game_id=e.game_id))
 UNION SELECT DISTINCT m.event_id FROM target_follow_match fm
 JOIN esport_match m ON m.id=fm.match_id JOIN telegram_chat c ON c.id=fm.chat_id AND c.active`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []common.EventID
	for rows.Next() {
		var id common.EventID
		if err := rows.Scan(&id.Value); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *TargetSubscriptionRepository) FollowersForMatch(ctx context.Context, id common.MatchID) ([]subscription.TargetSubscription, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT DISTINCT s.chat_id,s.kind,s.target_id,s.target_name,s.subscribed_at,s.mode
 FROM target_subscription s JOIN telegram_chat c ON c.id=s.chat_id AND c.active
 JOIN esport_match m ON m.id=$1 JOIN tournament_event e ON e.id=m.event_id
 JOIN chat_enabled_game g ON g.chat_id=c.id AND g.game_id=e.game_id
 WHERE s.active AND (EXISTS (SELECT 1 FROM match_team mt WHERE mt.match_id=m.id AND s.kind='TEAM' AND mt.team_id::text=s.target_id)
 OR EXISTS (SELECT 1 FROM match_team mt JOIN team_roster tr ON tr.team_id=mt.team_id WHERE mt.match_id=m.id AND s.kind='PLAYER' AND tr.player_id::text=s.target_id))`, id.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var subs []subscription.TargetSubscription
	for rows.Next() {
		var s subscription.TargetSubscription
		if err := rows.Scan(&s.ChatID.Value, &s.Kind, &s.TargetID, &s.TargetName, &s.SubscribedAt, &s.Mode); err != nil {
			return nil, err
		}
		s.Active = true
		subs = append(subs, s)
	}
	return subs, rows.Err()
}
func (r *TargetSubscriptionRepository) RecordFollowMatch(ctx context.Context, s subscription.TargetSubscription, id common.MatchID) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO target_follow_match(chat_id,kind,target_id,match_id) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, s.ChatID.Value, s.Kind, s.TargetID, id.Value)
	return err
}
