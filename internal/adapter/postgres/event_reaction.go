package postgres

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"github.com/jackc/pgx/v5"
)

func (r *CompetitionRepository) QueueEventReaction(ctx context.Context, id common.EventID, closing bool) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO event_reaction(event_id,closing) VALUES($1,$2)
 ON CONFLICT(event_id) DO UPDATE SET closing=excluded.closing, revision=DEFAULT, attempts=0, due_at=now(), dead=false`, id.Value, closing)
	return err
}

func (r *CompetitionRepository) ClaimEventReaction(ctx context.Context) (common.EventID, bool, int64, error) {
	var id common.EventID
	var closing bool
	var rev int64
	err := r.pool.QueryRow(ctx, `UPDATE event_reaction SET revision=DEFAULT, attempts=attempts+1, due_at=now()+interval '2 minutes'
 WHERE event_id=(SELECT event_id FROM event_reaction WHERE NOT dead AND due_at<=now() ORDER BY due_at,event_id LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING event_id,closing,revision`).Scan(&id.Value, &closing, &rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return common.EventID{}, false, 0, nil
	}
	return id, closing, rev, err
}

func (r *CompetitionRepository) FinishEventReaction(ctx context.Context, id common.EventID, rev int64, success bool) error {
	sql := `DELETE FROM event_reaction WHERE event_id=$1 AND revision=$2 AND due_at>now()`
	if !success {
		sql = `UPDATE event_reaction SET dead=attempts>=8, due_at=now()+interval '15 seconds'*least(attempts,8)
 WHERE event_id=$1 AND revision=$2 AND due_at>now()`
	}
	tag, err := r.pool.Exec(ctx, sql, id.Value, rev)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("event reaction lease lost")
	}
	return err
}
