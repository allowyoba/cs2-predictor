package postgres

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (r *CompetitionRepository) QueuePollClosures(ctx context.Context, match competition.Match) error {
	if !match.ShouldCancelPrediction() && match.Status != competition.MatchRunning && match.Status != competition.MatchFinished {
		return nil
	}
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO pending_poll_closure(poll_id)
 SELECT id FROM match_poll WHERE match_id=$1 AND (status='OPEN' OR ($2 AND status='CLOSED'))
 ORDER BY id ON CONFLICT DO NOTHING`, match.ID.Value, match.ShouldCancelPrediction())
	return err
}

func (r *CompetitionRepository) DeliverPollClosures(ctx context.Context, at time.Time, closePoll func(context.Context, common.PollID, prediction.PollStatus) error) (int, error) {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO pending_poll_closure(poll_id)
 SELECT id FROM match_poll WHERE status='OPEN' AND closes_at <= $1 ORDER BY id ON CONFLICT DO NOTHING`, at)
	if err != nil {
		return 0, err
	}
	var count int
	var failures []error
	for i := 0; i < 64; i++ {
		var id common.PollID
		var rev uuid.UUID
		// Reserve one at a time so a lost process delays only its current poll.
		err := executor(ctx, r.pool).QueryRow(ctx, `UPDATE pending_poll_closure SET
 revision=DEFAULT, attempts=attempts+1,retry_at=now()+interval '5 seconds'*(1<<least(attempts,5))
 WHERE poll_id=(SELECT poll_id FROM pending_poll_closure WHERE retry_at<=now()
 ORDER BY retry_at,poll_id LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING poll_id,revision`).Scan(&id.Value, &rev)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return count, errors.Join(append(failures, err)...)
		}
		changed := false
		err = RunInTx(ctx, r.pool, func(ctx context.Context) error {
			return r.applyPollClosure(ctx, id, rev, at, closePoll, &changed)
		})
		if err != nil {
			failures = append(failures, err)
		} else if changed {
			count++
		}
	}
	return count, errors.Join(failures...)
}

func (r *CompetitionRepository) applyPollClosure(ctx context.Context, id common.PollID, rev uuid.UUID, at time.Time, closePoll func(context.Context, common.PollID, prediction.PollStatus) error, changed *bool) error {
	ex := executor(ctx, r.pool)
	var match competition.Match
	var status prediction.PollStatus
	var deadline time.Time
	// Lock in writer order before checking ownership and making the irreversible call.
	err := ex.QueryRow(ctx, `SELECT m.id,m.status FROM esport_match m JOIN match_poll p ON p.match_id=m.id
 WHERE p.id=$1 FOR SHARE OF m`, id.Value).Scan(&match.ID.Value, &match.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	err = ex.QueryRow(ctx, `SELECT p.status,p.closes_at FROM match_poll p JOIN pending_poll_closure q ON p.id=q.poll_id
 WHERE p.id=$1 AND p.match_id=$2 AND q.revision=$3 FOR UPDATE OF p,q`, id.Value, match.ID.Value, rev).Scan(&status, &deadline)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	target := prediction.PollClosed
	if match.ShouldCancelPrediction() {
		target = prediction.PollCancelled
	}
	if closureRequired(match, status, target, deadline, at) {
		if err := closePoll(ctx, id, target); err != nil {
			return err
		}
		*changed = true
	}
	if match.Status == competition.MatchFinished && status != prediction.PollCancelled {
		if _, err := ex.Exec(ctx, `UPDATE pending_match_settlement SET retry_at=now(),generation=DEFAULT WHERE match_id=$1`, match.ID.Value); err != nil {
			return err
		}
	}
	_, err = ex.Exec(ctx, `DELETE FROM pending_poll_closure WHERE poll_id=$1 AND revision=$2`, id.Value, rev)
	return err
}

func closureRequired(match competition.Match, status, target prediction.PollStatus, deadline, at time.Time) bool {
	return status != prediction.PollCancelled && status != target && (match.ShouldCancelPrediction() || match.Status == competition.MatchRunning || match.Status == competition.MatchFinished || !deadline.After(at))
}
