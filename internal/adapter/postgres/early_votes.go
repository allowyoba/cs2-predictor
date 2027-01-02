package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/prediction"
)

func lockTelegramPollID(ctx context.Context, ex dbtx, telegramPollID string) error {
	_, err := ex.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 109))", telegramPollID)
	return err
}

func voteOptions(vote prediction.TelegramVote) (*int, *string) {
	var option *int
	if len(vote.OptionIDs) == 1 {
		option = &vote.OptionIDs[0]
	}
	var persistentID *string
	if len(vote.OptionPersistentIDs) == 1 {
		persistentID = &vote.OptionPersistentIDs[0]
	}
	return option, persistentID
}

// Commit the receipt and replay data together before acknowledging Telegram.
func (r *PredictionRepository) EnqueueTelegramVote(ctx context.Context, botID int64, poll string, vote prediction.TelegramVote) (bool, error) {
	option, persistentID := voteOptions(vote)
	return claimOnce(ctx, r.pool, `WITH receipt AS (
 INSERT INTO telegram_vote_receipt(bot_id,update_id,received_at)
 VALUES ($1,$2,$3) ON CONFLICT DO NOTHING RETURNING update_id,received_at
 )
 INSERT INTO early_telegram_vote(telegram_poll_id,update_id,user_id,option_index,username,display_name,received_at,telegram_persistent_id)
 SELECT $4,update_id,$5,$6,$7,$8,received_at,$9 FROM receipt ON CONFLICT DO NOTHING`,
		botID, vote.UpdateID, vote.ReceivedAt, poll, vote.UserID.Value, option, vote.Username, vote.DisplayName, persistentID)
}

// Load the poll once under the same row lock as closure and settlement.
func (r *PredictionRepository) WithTelegramPoll(ctx context.Context, telegramID string, apply func(context.Context, prediction.Poll) error) error {
	return r.withQueuedVotes(ctx, telegramID, `p.telegram_poll_id=$1`, "", apply)
}

// A busy poll keeps its durable receipts for the next sweep.
func (r *PredictionRepository) WithPendingPoll(ctx context.Context, id common.PollID, apply func(context.Context, prediction.Poll) error) error {
	return r.withQueuedVotes(ctx, id.Value, `p.id=$1 AND p.status IN ('OPEN','CLOSED')`, " SKIP LOCKED", apply)
}

func (r *PredictionRepository) withQueuedVotes(ctx context.Context, key any, filter, lock string, apply func(context.Context, prediction.Poll) error) error {
	filter += " AND EXISTS (SELECT FROM early_telegram_vote v WHERE v.telegram_poll_id=p.telegram_poll_id)"
	return r.withLockedPoll(ctx, key, filter, "FOR NO KEY UPDATE OF p"+lock, apply)
}

func (r *PredictionRepository) withLockedPoll(ctx context.Context, key any, filter, lock string, apply func(context.Context, prediction.Poll) error) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		row := executor(ctx, r.pool).QueryRow(ctx, pollSelect+" WHERE "+filter+" "+lock, key)
		poll, err := r.scanPoll(ctx, row)
		if err != nil || poll == nil {
			return err
		}
		return apply(ctx, *poll)
	})
}

func (r *PredictionRepository) BufferEarlyVote(ctx context.Context, telegramPollID string, vote prediction.TelegramVote) (bool, error) {
	var buffered bool
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		if err := lockTelegramPollID(ctx, ex, telegramPollID); err != nil {
			return err
		}
		var bound bool
		if err := ex.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM match_poll WHERE telegram_poll_id=$1)", telegramPollID).Scan(&bound); err != nil || bound {
			return err
		}
		option, persistentID := voteOptions(vote)
		_, err := ex.Exec(ctx, `
			INSERT INTO early_telegram_vote(telegram_poll_id, update_id, user_id, option_index, username, display_name, received_at, telegram_persistent_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`,
			telegramPollID, vote.UpdateID, vote.UserID.Value, option, vote.Username, vote.DisplayName, vote.ReceivedAt, persistentID)
		buffered = err == nil
		return err
	})
	return buffered, err
}

func (r *PredictionRepository) ReplayEarlyVotes(ctx context.Context, telegramPollID string, apply func(context.Context, []prediction.TelegramVote) error) error {
	tx, ok := ctx.Value(txKey{}).(pgx.Tx)
	if !ok {
		return RunInTx(ctx, r.pool, func(ctx context.Context) error {
			return r.ReplayEarlyVotes(ctx, telegramPollID, apply)
		})
	}
	var pending bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM early_telegram_vote WHERE telegram_poll_id=$1)", telegramPollID).Scan(&pending); err != nil || !pending {
		return err
	}
	// Replay errors must leave Telegram's assigned ID and the queued votes intact.
	replay, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	return runTransaction(ctx, replay, func(ctx context.Context) error {
		votes, err := r.takeEarlyVotes(ctx, telegramPollID)
		if err != nil {
			return err
		}
		return apply(ctx, votes)
	})
}

func (r *PredictionRepository) PollsWithEarlyVotes(ctx context.Context, after *common.PollID) ([]common.PollID, error) {
	var cursor *uuid.UUID
	if after != nil {
		cursor = &after.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT DISTINCT p.id FROM early_telegram_vote v
		JOIN match_poll p ON p.telegram_poll_id=v.telegram_poll_id
		WHERE p.status IN ('OPEN','CLOSED') AND ($1::uuid IS NULL OR p.id>$1) ORDER BY p.id LIMIT 64`, cursor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.PollID
	for rows.Next() {
		var poll common.PollID
		if err := rows.Scan(&poll.Value); err != nil {
			return nil, err
		}
		out = append(out, poll)
	}
	return out, rows.Err()
}

func (r *PredictionRepository) EarlyVoteAllowed(ctx context.Context, id common.MatchID, at time.Time) (bool, error) {
	var allowed bool
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT
		CASE WHEN status IN ('NOT_STARTED','POSTPONED') THEN COALESCE(actual_started_at > $2,true)
		     WHEN status IN ('RUNNING','FINISHED') THEN COALESCE(actual_started_at > $2,false)
		     ELSE false END FROM esport_match WHERE id=$1`, id.Value, at).Scan(&allowed)
	return allowed, err
}

func (r *PredictionRepository) takeEarlyVotes(ctx context.Context, telegramPollID string) ([]prediction.TelegramVote, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH taken AS (
			DELETE FROM early_telegram_vote WHERE telegram_poll_id=$1
			RETURNING update_id, user_id, option_index, username, display_name, received_at, telegram_persistent_id
		)
		SELECT update_id, user_id, option_index, username, display_name, received_at, telegram_persistent_id
		-- Concurrent polls upsert shared profiles. Lock them in the same order.
        FROM taken ORDER BY user_id, received_at, update_id`, telegramPollID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []prediction.TelegramVote
	for rows.Next() {
		var vote prediction.TelegramVote
		var option *int
		var persistentID *string
		if err := rows.Scan(&vote.UpdateID, &vote.UserID.Value, &option, &vote.Username, &vote.DisplayName, &vote.ReceivedAt, &persistentID); err != nil {
			return nil, err
		}
		if option != nil {
			vote.OptionIDs = []int{*option}
		}
		if persistentID != nil {
			vote.OptionPersistentIDs = []string{*persistentID}
		}
		out = append(out, vote)
	}
	return out, rows.Err()
}

func (r *PredictionRepository) HasPendingEarlyVotes(ctx context.Context, id common.PollID) (bool, error) {
	var pending bool
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM match_poll p JOIN early_telegram_vote v ON v.telegram_poll_id=p.telegram_poll_id
			WHERE p.id=$1 AND p.status<>'CANCELLED'
		)`, id.Value).Scan(&pending)
	return pending, err
}
