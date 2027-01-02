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
	return r.applyOddsVote(ctx, botID, updateID, nil)
}

func (r *OddsRepository) applyOddsVote(ctx context.Context, botID, updateID int64, lease *time.Time) error {
	var outcome error
	err := RunInTx(ctx, r.pool, func(tx context.Context) error {
		var v prediction.Vote
		var chat common.ChatID
		err := executor(tx, r.pool).QueryRow(tx, `DELETE FROM telegram_odds_vote_inbox
 WHERE bot_id=$1 AND update_id=$2
 AND ($3::timestamptz IS NULL OR (retry_at=$3 AND retry_at>clock_timestamp()))
 RETURNING poll_id,chat_id,user_id,option_index,username,display_name,received_at`,
			botID, updateID, lease).Scan(&v.PollID.Value, &chat.Value, &v.UserID.Value, &v.OptionIndex, &v.Username, &v.DisplayName, &v.VotedAt)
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

// Split gateways must agree on the verified identity before accepting updates.
func (r *OddsRepository) BindGameBot(ctx context.Context, botID int64) error {
	if botID <= 0 {
		return errors.New("invalid game bot identity")
	}
	var bound int64
	err := r.pool.QueryRow(ctx, `INSERT INTO game_bot_identity (bot_id) VALUES ($1)
 ON CONFLICT (singleton) DO UPDATE SET bot_id=game_bot_identity.bot_id
 RETURNING bot_id`, botID).Scan(&bound)
	if err != nil {
		return err
	}
	if bound != botID {
		return errors.New("game bot identity mismatch")
	}
	return nil
}

func (r *OddsRepository) RecoverGameOddsVotes(ctx context.Context) error {
	return r.recoverOddsVotes(ctx, nil)
}

func (r *OddsRepository) RecoverOddsVotes(ctx context.Context, botID int64) error {
	return r.recoverOddsVotes(ctx, &botID)
}

// A failed or interrupted batch becomes available again without holding a session.
func (r *OddsRepository) recoverOddsVotes(ctx context.Context, botID *int64) error {
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Rank only a bounded prefix. Lock the selected receipts, not the entire lookahead.
	rows, err := r.pool.Query(work, `WITH candidates AS (
 SELECT bot_id,update_id,poll_id,retry_at FROM telegram_odds_vote_inbox
 WHERE bot_id=COALESCE($1::bigint,(SELECT bot_id FROM game_bot_identity)) AND retry_at<=now()
 ORDER BY retry_at,update_id LIMIT 128
 ), ranked AS (
 SELECT *,row_number() OVER (PARTITION BY poll_id ORDER BY retry_at,update_id) AS turn FROM candidates
 ), pending AS (
 SELECT v.bot_id,v.update_id,r.turn,r.retry_at FROM ranked r
 JOIN telegram_odds_vote_inbox v USING(bot_id,update_id)
 WHERE v.retry_at<=now()
 ORDER BY r.turn,r.retry_at,r.update_id LIMIT 32 FOR UPDATE OF v SKIP LOCKED
 ), leased AS (
 UPDATE telegram_odds_vote_inbox v SET retry_at=now()+interval '30 seconds'
 FROM pending p WHERE v.bot_id=p.bot_id AND v.update_id=p.update_id
 RETURNING v.bot_id,v.update_id,v.poll_id,v.retry_at,p.turn,p.retry_at AS due
 ) SELECT bot_id,update_id,poll_id,retry_at FROM leased ORDER BY turn,due,update_id`, botID)
	if err != nil {
		return err
	}
	type claim struct {
		BotID int64
		ID    int64
		Poll  uuid.UUID
		Until time.Time
	}
	claims, err := pgx.CollectRows(rows, pgx.RowToStructByPos[claim])
	if err != nil {
		return err
	}
	var failures []error
	stalled := make(map[uuid.UUID]bool)
	for _, c := range claims {
		if work.Err() != nil {
			return work.Err()
		}
		if stalled[c.Poll] {
			continue
		}
		item, stop := context.WithTimeout(work, 2*time.Second)
		err := r.applyOddsVote(item, c.BotID, c.ID, &c.Until)
		// A slow poll keeps its leases for the next sweep. Other polls can still run.
		if err != nil && errors.Is(item.Err(), context.DeadlineExceeded) {
			stalled[c.Poll] = true
		}
		stop()
		if err != nil && !errors.Is(err, pgx.ErrNoRows) && !errors.Is(err, prediction.ErrOddsContestClosed) && !errors.Is(err, prediction.ErrOddsVoteSuperseded) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
