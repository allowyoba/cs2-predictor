package postgres

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var errSnapshotSuperseded = errors.New("match snapshot superseded")

// The global batch covers every subscribed chat. Never fetch ahead of the consumer.
func (r *CompetitionRepository) BeginSnapshot(ctx context.Context, tick time.Duration) (int64, error) {
	var revision int64
	err := r.pool.QueryRow(ctx, `INSERT INTO match_snapshot(singleton,revision,next_at)
 SELECT true,1,now()+$1::interval WHERE NOT EXISTS (SELECT 1 FROM match_snapshot WHERE payload IS NOT NULL OR next_at>now())
 ON CONFLICT(singleton) DO UPDATE SET revision=match_snapshot.revision+1,next_at=excluded.next_at
 WHERE match_snapshot.payload IS NULL AND match_snapshot.next_at<=now() RETURNING revision`, tick).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return revision, err
}

func (r *CompetitionRepository) PublishSnapshot(ctx context.Context, revision int64, payload []byte) error {
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE match_snapshot SET payload=$2,queued_at=now(),attempts=0,retry_at=NULL
 WHERE revision=$1 AND payload IS NULL`, revision, payload)
	if err == nil && tag.RowsAffected() != 1 {
		return errSnapshotSuperseded
	}
	return err
}

const snapshotReady = "payload IS NOT NULL AND (attempts=0 OR retry_at IS NULL OR retry_at<=now())"

// The consumer holds the dedicated apply lock. Reclaiming invalidates an interrupted ACK.
func (r *CompetitionRepository) ReadSnapshot(ctx context.Context) (int64, []byte, int, error) {
	var revision int64
	var data []byte
	var attempts int
	err := r.pool.QueryRow(ctx, `UPDATE match_snapshot SET revision=revision+1,attempts=attempts+1,
 retry_at=now()+CASE attempts WHEN 0 THEN interval '5 seconds' ELSE interval '15 seconds' END
 WHERE `+snapshotReady+` RETURNING revision,payload,attempts`).Scan(&revision, &data, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, 0, nil
	}
	return revision, data, attempts, err
}

// A committed prefix starts a new retry budget for the remaining work.
func (r *CompetitionRepository) CheckpointSnapshot(ctx context.Context, revision int64, payload []byte) error {
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE match_snapshot SET payload=$2,attempts=1,retry_at=now()+interval '5 seconds'
 WHERE revision=$1 AND payload IS NOT NULL AND attempts>0`, revision, payload)
	if err == nil && tag.RowsAffected() != 1 {
		return errSnapshotSuperseded
	}
	return err
}

func (r *CompetitionRepository) FinishSnapshot(ctx context.Context, revision int64, abandon bool) error {
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE match_snapshot SET payload=NULL,queued_at=NULL,attempts=0,retry_at=NULL,
 abandoned=abandoned+CASE WHEN $2 THEN 1 ELSE 0 END,
 abandoned_at=CASE WHEN $2 THEN now() ELSE abandoned_at END
 WHERE revision=$1 AND payload IS NOT NULL`, revision, abandon)
	if err == nil && tag.RowsAffected() != 1 {
		return errSnapshotSuperseded
	}
	return err
}

func (r *CompetitionRepository) SnapshotSchedule(ctx context.Context, rev int64) (competition.SnapshotSchedule, error) {
	var state competition.SnapshotSchedule
	var ids []uuid.UUID
	var regular, full *time.Time
	err := r.pool.QueryRow(ctx, `SELECT regular_at,full_at,full_started,retry_events FROM match_snapshot
 WHERE revision=$1 AND payload IS NULL`, rev).Scan(&regular, &full, &state.FullStarted, &ids)
	if err != nil {
		return state, err
	}
	if regular != nil {
		state.Regular = *regular
	}
	if full != nil {
		state.Full = *full
	}
	for _, id := range ids {
		state.Retry = append(state.Retry, common.EventID{Value: id})
	}
	return state, nil
}

func (r *CompetitionRepository) SaveSnapshotSchedule(ctx context.Context, rev int64, state competition.SnapshotSchedule) error {
	ids := make([]uuid.UUID, len(state.Retry))
	for i, id := range state.Retry {
		ids[i] = id.Value
	}
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE match_snapshot SET regular_at=$2,full_at=$3,full_started=$4,retry_events=$5
 WHERE revision=$1 AND payload IS NULL`, rev, state.Regular, state.Full, state.FullStarted, ids)
	if err == nil && tag.RowsAffected() != 1 {
		return errSnapshotSuperseded
	}
	return err
}
