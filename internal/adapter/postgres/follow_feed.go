package postgres

import (
	"context"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

const followsCurrentParticipants = `EXISTS (
 SELECT 1 FROM match_team mt
 LEFT JOIN team_roster tr ON tr.team_id=mt.team_id AND tr.player_id=ts.player_id
 WHERE mt.match_id=m.id AND (mt.team_id=ts.team_id OR tr.player_id IS NOT NULL))`

// A recorded match remains in historical stats after a roster or opponent change.
const currentRecordedFollow = `ts.active
 AND EXISTS (SELECT 1 FROM tournament_event e JOIN chat_enabled_game g ON g.game_id=e.game_id
             WHERE e.id=m.event_id AND g.chat_id=ts.chat_id)
 AND ` + followsCurrentParticipants

func (r *TargetSubscriptionRepository) CandidateEventIDs(ctx context.Context) ([]common.EventID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT DISTINCT e.id FROM target_subscription s
 JOIN telegram_chat c ON c.id=s.chat_id AND c.active
 LEFT JOIN team t ON t.id=s.team_id LEFT JOIN player p ON p.id=s.player_id
 JOIN chat_enabled_game g ON g.chat_id=s.chat_id AND g.game_id=COALESCE(t.game_id,p.game_id)
 JOIN tournament_event e ON e.game_id=g.game_id AND e.status IN ('UPCOMING','RUNNING')
 WHERE s.active
 UNION SELECT DISTINCT m.event_id FROM target_follow_match fm
 JOIN target_subscription s ON s.id=fm.subscription_id
 JOIN telegram_chat c ON c.id=s.chat_id AND c.active
 JOIN esport_match m ON m.id=fm.match_id
 JOIN match_poll mp ON mp.match_id=m.id AND mp.chat_id=s.chat_id
 LEFT JOIN match_settlement ms ON ms.poll_id=mp.id
 WHERE m.status NOT IN ('CANCELLED','FORFEIT')
 AND (ms.poll_id IS NULL OR ms.settled_at >= now()-interval '7 days')`)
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
	return r.targets(ctx, `WITH followers AS (
 SELECT ts.id FROM match_team mt JOIN target_subscription ts ON ts.team_id=mt.team_id
 WHERE mt.match_id=$1 AND ts.active
 UNION SELECT ts.id FROM match_team mt JOIN team_roster tr ON tr.team_id=mt.team_id
 JOIN target_subscription ts ON ts.player_id=tr.player_id WHERE mt.match_id=$1 AND ts.active)
 `+targetSelect+` JOIN followers f ON f.id=s.id
 JOIN telegram_chat c ON c.id=s.chat_id AND c.active
 JOIN esport_match m ON m.id=$1 JOIN tournament_event e ON e.id=m.event_id
 JOIN chat_enabled_game g ON g.chat_id=c.id AND g.game_id=e.game_id`, id.Value)
}
func (r *TargetSubscriptionRepository) RecordFollowMatch(ctx context.Context, s subscription.TargetSubscription, id common.MatchID) error {
	column, err := targetColumn(s.Kind)
	if err != nil {
		return err
	}
	_, err = executor(ctx, r.pool).Exec(ctx, `INSERT INTO target_follow_match(subscription_id,match_id)
 SELECT id,$3 FROM target_subscription WHERE chat_id=$1 AND `+column+`=$2 ON CONFLICT DO NOTHING`, s.ChatID.Value, s.TargetID, id.Value)
	return err
}
