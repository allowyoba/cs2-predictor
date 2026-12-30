package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

func (r *OddsRepository) InternalOddsSnapshot(ctx context.Context, poll common.PollID) (*oddsmodel.Snapshot, error) {
	var snapshot oddsmodel.Snapshot
	err := executor(ctx, r.pool).QueryRow(ctx,
		"SELECT snapshot FROM poll_internal_odds_snapshot WHERE poll_id=$1", poll.Value).Scan(&snapshot)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func (r *OddsRepository) SaveInternalOddsSnapshot(ctx context.Context, poll common.PollID, snapshot oddsmodel.Snapshot) (*oddsmodel.Snapshot, error) {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return nil, err
	}
	tag, err := executor(ctx, r.pool).Exec(ctx,
		"INSERT INTO poll_internal_odds_snapshot(poll_id,snapshot) VALUES($1,$2::jsonb) ON CONFLICT DO NOTHING",
		poll.Value, string(raw))
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 1 {
		return &snapshot, nil
	}
	return r.InternalOddsSnapshot(ctx, poll)
}
