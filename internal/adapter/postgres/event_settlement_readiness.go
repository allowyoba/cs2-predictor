package postgres

import (
	"context"

	"cs2predictor/internal/platform/common"
)

func (r *ScoringRepository) EventSettlementsReady(ctx context.Context, chatID common.ChatID, eventID common.EventID) (bool, error) {
	ex := executor(ctx, r.pool)
	// Serialize the recap's reads with vote changes and settlements for this chat.
	if _, err := ex.Exec(ctx, `
		WITH locked AS (
			SELECT p.id
			FROM match_poll p JOIN esport_match m ON m.id=p.match_id
			WHERE p.chat_id=$1 AND m.event_id=$2 AND p.status<>'CANCELLED' AND m.status='FINISHED'
			ORDER BY p.id FOR SHARE OF p
		)
		SELECT count(*) FROM locked`, chatID.Value, eventID.Value); err != nil {
		return false, err
	}

	return eventSettlementsReady(ctx, ex, chatID, eventID)
}

func eventSettlementsReady(ctx context.Context, ex dbtx, chatID common.ChatID, eventID common.EventID) (bool, error) {
	var ready bool
	err := ex.QueryRow(ctx, `
		SELECT NOT EXISTS (
			SELECT 1
			FROM match_poll p
			JOIN esport_match m ON m.id=p.match_id
			LEFT JOIN match_settlement s ON s.poll_id=p.id
			WHERE p.chat_id=$1 AND m.event_id=$2 AND p.status<>'CANCELLED' AND m.status='FINISHED'
				AND (
					s.needs_vote_recount OR
					EXISTS (SELECT 1 FROM early_telegram_vote v WHERE v.telegram_poll_id=p.telegram_poll_id) OR
					(s.poll_id IS NULL AND EXISTS (SELECT 1 FROM prediction_vote v WHERE v.poll_id=p.id))
				)
				AND (p.first_team_id IS NULL OR p.second_team_id IS NULL OR EXISTS (
					SELECT 1 FROM match_team a JOIN match_team b ON b.match_id=a.match_id AND b.position<>a.position
					WHERE a.match_id=m.id AND a.team_id=p.first_team_id AND b.team_id=p.second_team_id
				))
		)`, chatID.Value, eventID.Value).Scan(&ready)
	return ready, err
}
