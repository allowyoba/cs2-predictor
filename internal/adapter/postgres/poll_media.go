package postgres

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
)

func (r *ChatRepository) PollMediaMode(ctx context.Context, id common.ChatID) (string, error) {
	var mode string
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT mode FROM chat_poll_media WHERE chat_id=$1`, id.Value).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return "PHOTO", nil
	}
	return mode, err
}
func (r *ChatRepository) SetPollMediaMode(ctx context.Context, id common.ChatID, mode string) error {
	if mode != "NONE" && mode != "PHOTO" && mode != "ANIMATION" {
		return fmt.Errorf("invalid poll media mode")
	}
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO chat_poll_media(chat_id,mode) VALUES($1,$2) ON CONFLICT(chat_id) DO UPDATE SET mode=excluded.mode`, id.Value, mode)
	return err
}

func (r *ChatRepository) PollPreviewMatch(ctx context.Context, id common.ChatID) (*common.MatchID, error) {
	var match common.MatchID
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT m.id FROM (
			SELECT p.match_id FROM match_poll p WHERE p.chat_id=$1 AND p.status='OPEN'
			UNION
			SELECT candidate.id FROM event_subscription s
			JOIN esport_match candidate ON candidate.event_id=s.event_id
			WHERE s.chat_id=$1 AND s.active AND candidate.status IN ('NOT_STARTED','RUNNING')
		) candidates
		JOIN esport_match m ON m.id=candidates.match_id
		WHERE m.status IN ('NOT_STARTED','RUNNING')
		AND EXISTS (SELECT 1 FROM match_team t WHERE t.match_id=m.id HAVING count(*)=2)
		ORDER BY m.scheduled_at NULLS LAST,m.id LIMIT 1`, id.Value).Scan(&match.Value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &match, err
}
