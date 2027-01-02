package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

// Only the current webhook owner can commit the authorized choice.
func (r *OddsRepository) EnqueueOddsVote(ctx context.Context, botID, updateID int64, token uuid.UUID, chat common.ChatID, v prediction.Vote) error {
	tag, err := r.pool.Exec(ctx, `WITH receipt AS (
 UPDATE processed_telegram_update SET lease_token=NULL,lease_until=NULL,processed_at=now()
 WHERE update_id=$1 AND lease_token=$2 AND lease_until>clock_timestamp() AND first_received_at IS NOT NULL
 RETURNING update_id,first_received_at
 )
 INSERT INTO telegram_odds_vote_inbox(bot_id,update_id,poll_id,chat_id,user_id,option_index,username,display_name,received_at)
 SELECT $3,update_id,$4,$5,$6,$7,$8,$9,first_received_at FROM receipt`,
		updateID, token, botID, v.PollID.Value, chat.Value, v.UserID.Value, v.OptionIndex, v.Username, v.DisplayName)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("odds vote lease lost")
	}
	return err
}

func (r *OddsRepository) ApplyOddsVote(ctx context.Context, botID, updateID int64) error {
	var outcome error
	err := RunInTx(ctx, r.pool, func(tx context.Context) error {
		var v prediction.Vote
		var chat common.ChatID
		err := executor(tx, r.pool).QueryRow(tx, `DELETE FROM telegram_odds_vote_inbox
 WHERE bot_id=$1 AND update_id=$2 RETURNING poll_id,chat_id,user_id,option_index,username,display_name,received_at`,
			botID, updateID).Scan(&v.PollID.Value, &chat.Value, &v.UserID.Value, &v.OptionIndex, &v.Username, &v.DisplayName, &v.VotedAt)
		if err != nil {
			return err
		}
		outcome = r.saveOddsVote(tx, chat, v, &updateID)
		if errors.Is(outcome, prediction.ErrOddsVoteSuperseded) || errors.Is(outcome, prediction.ErrOddsContestClosed) {
			return nil
		}
		return outcome
	})
	if err != nil {
		return err
	}
	return outcome
}

// A failed or interrupted batch becomes available again without holding a session.
func (r *OddsRepository) RecoverOddsVotes(ctx context.Context, botID int64) error {
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := r.pool.Query(work, `WITH pending AS (
 SELECT update_id FROM telegram_odds_vote_inbox WHERE bot_id=$1 AND retry_at<=now()
 ORDER BY retry_at,update_id LIMIT 32 FOR UPDATE SKIP LOCKED
 )
 UPDATE telegram_odds_vote_inbox v SET retry_at=now()+interval '30 seconds'
 FROM pending p WHERE v.bot_id=$1 AND v.update_id=p.update_id RETURNING v.update_id`, botID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if work.Err() != nil {
			return work.Err()
		}
		item, stop := context.WithTimeout(work, 2*time.Second)
		err := r.ApplyOddsVote(item, botID, id)
		stop()
		if err != nil && !errors.Is(err, pgx.ErrNoRows) && !errors.Is(err, prediction.ErrOddsContestClosed) && !errors.Is(err, prediction.ErrOddsVoteSuperseded) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
