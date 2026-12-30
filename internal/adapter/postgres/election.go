package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ElectionRepository struct{ pool *pgxpool.Pool }

func NewElectionRepository(pool *pgxpool.Pool) *ElectionRepository {
	return &ElectionRepository{pool: pool}
}

const ballotColumns = `chat_id,year,round,candidates,topic_id,COALESCE(poll_id,''),message_id,deadline,closed,counts,finished,winner_id`

func scanBallot(row pgx.Row) (*election.Ballot, error) {
	var b election.Ballot
	var candidates, counts []byte
	err := row.Scan(&b.ChatID, &b.Year, &b.Round, &candidates, &b.TopicID, &b.PollID, &b.MessageID, &b.Deadline, &b.Closed, &counts, &b.Finished, &b.WinnerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(candidates, &b.Candidates); err != nil {
		return nil, err
	}
	err = json.Unmarshal(counts, &b.Counts)
	return &b, err
}
func (r *ElectionRepository) Find(ctx context.Context, chatID int64, year, round int) (*election.Ballot, error) {
	return scanBallot(executor(ctx, r.pool).QueryRow(ctx, `SELECT `+ballotColumns+` FROM annual_election WHERE chat_id=$1 AND year=$2 AND round=$3`, chatID, year, round))
}
func (r *ElectionRepository) Pending(ctx context.Context) ([]election.Ballot, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT `+ballotColumns+` FROM annual_election
		WHERE NOT finished AND send_attempt IS NULL AND (poll_id IS NULL OR closed OR closure_check_at IS NULL) ORDER BY deadline`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []election.Ballot
	for rows.Next() {
		b, err := scanBallot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}
func (r *ElectionRepository) Create(ctx context.Context, b election.Ballot) (bool, error) {
	data, err := json.Marshal(b.Candidates)
	if err != nil {
		return false, err
	}
	return claimOnce(ctx, executor(ctx, r.pool), `INSERT INTO annual_election(chat_id,year,round,candidates,topic_id,deadline,finished) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, b.ChatID, b.Year, b.Round, data, b.TopicID, b.Deadline, b.Finished)
}
func (r *ElectionRepository) ClaimSend(ctx context.Context, b election.Ballot) (string, error) {
	if InTransaction(ctx) {
		return "", errors.New("election reservation requires independent commit")
	}
	var token string
	err := r.pool.QueryRow(ctx, `UPDATE annual_election SET send_attempt=gen_random_uuid()
 WHERE chat_id=$1 AND year=$2 AND round=$3 AND poll_id IS NULL AND NOT closed AND NOT finished AND send_attempt IS NULL
 RETURNING send_attempt::text`, b.ChatID, b.Year, b.Round).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return token, err
}
func (r *ElectionRepository) ReleaseSend(ctx context.Context, b election.Ballot, token string) error {
	tag, err := r.pool.Exec(ctx, `UPDATE annual_election SET send_attempt=NULL WHERE chat_id=$1 AND year=$2 AND round=$3 AND send_attempt=$4::uuid AND poll_id IS NULL`, b.ChatID, b.Year, b.Round, token)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("election reservation changed")
	}
	return err
}
func (r *ElectionRepository) Sent(ctx context.Context, b election.Ballot, token string) error {
	// Older published ballots without a queued check still use the legacy close path.
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		WITH sent AS (
			UPDATE annual_election SET send_attempt=NULL,poll_id=$4,message_id=$5,deadline=$6,
				closure_check_at=$6::timestamptz+interval '2 minutes'
			WHERE chat_id=$1 AND year=$2 AND round=$3 AND poll_id IS NULL AND NOT closed AND NOT finished AND send_attempt=$7::uuid
			RETURNING chat_id,topic_id,poll_id,message_id,closure_check_at
		)
		INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,next_attempt_at)
		SELECT gen_random_uuid(),'ELECTION',poll_id,'telegram.annual-election-check',
			jsonb_build_object('chatId',chat_id,'messageId',message_id,'topic',topic_id),now(),closure_check_at
		FROM sent`, b.ChatID, b.Year, b.Round, b.PollID, b.MessageID, b.Deadline, token)
	if err == nil && tag.RowsAffected() == 0 {
		existing, readErr := r.Find(ctx, b.ChatID, b.Year, b.Round)
		if readErr != nil {
			return readErr
		}
		if existing == nil || existing.PollID != b.PollID || existing.MessageID != b.MessageID {
			return errors.New("election reservation changed")
		}
	}
	return err
}
func (r *ElectionRepository) FindByPollID(ctx context.Context, id string) (*election.Ballot, error) {
	return scanBallot(executor(ctx, r.pool).QueryRow(ctx, `SELECT `+ballotColumns+` FROM annual_election WHERE poll_id=$1`, id))
}

const dueElectionCheck = `chat_id=@chat AND message_id=@message AND topic_id IS NOT DISTINCT FROM @topic::bigint
	AND closure_check_at<=now() AND deadline BETWEEN now()-interval '1 day' AND now()-interval '2 minutes'
	AND EXISTS(SELECT 1 FROM telegram_chat c WHERE c.id=annual_election.chat_id AND c.active)`

func (r *ElectionRepository) BeginElectionCheck(ctx context.Context, pollID string, id common.ChatID, messageID int64, topic *int64) (*election.Ballot, error) {
	return scanBallot(executor(ctx, r.pool).QueryRow(ctx, `SELECT `+ballotColumns+` FROM annual_election
		WHERE poll_id=@poll AND NOT closed AND NOT finished AND `+dueElectionCheck,
		pgx.NamedArgs{"poll": pollID, "chat": id.Value, "message": messageID, "topic": topic}))
}

func (r *ElectionRepository) CompleteElectionCheck(ctx context.Context, b election.Ballot, counts []int) (bool, error) {
	return r.closeBallot(ctx, b.PollID, counts, &b)
}

func (r *ElectionRepository) CloseBallot(ctx context.Context, pollID string, counts []int) (bool, error) {
	return r.closeBallot(ctx, pollID, counts, nil)
}

func (r *ElectionRepository) closeBallot(ctx context.Context, pollID string, counts []int, checked *election.Ballot) (bool, error) {
	if len(counts) < 2 || len(counts) > 3 {
		return false, nil
	}
	for _, n := range counts {
		if n < 0 {
			return false, nil
		}
	}
	data, err := json.Marshal(counts)
	if err != nil {
		return false, err
	}
	// The terminal update ID also protects the final snapshot after a rollback.
	update := `UPDATE annual_election
		SET counts=@counts,closed=true,last_update_id=9223372036854775807
		WHERE poll_id=@poll AND NOT finished AND NOT closed
		AND jsonb_array_length(candidates)=jsonb_array_length(@counts::jsonb)`
	args := pgx.NamedArgs{"poll": pollID, "counts": data}
	if checked != nil {
		update += " AND " + dueElectionCheck
		args["chat"], args["message"], args["topic"] = checked.ChatID, checked.MessageID, checked.TopicID
	}
	return claimOnce(ctx, executor(ctx, r.pool), update, args)
}

func (r *ElectionRepository) Finish(ctx context.Context, b election.Ballot) (bool, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE annual_election SET finished=true,winner_id=$4 WHERE chat_id=$1 AND year=$2 AND round=$3 AND NOT finished AND send_attempt IS NULL`, b.ChatID, b.Year, b.Round, b.WinnerID)
	return tag.RowsAffected() == 1, err
}
func (r *ElectionRepository) Awards(ctx context.Context, userID int64) ([]election.Award, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT e.year,e.chat_id,COALESCE(c.title,e.chat_id::text),e.message_id,e.topic_id,e.candidates,e.counts FROM annual_election e LEFT JOIN telegram_chat c ON c.id=e.chat_id WHERE e.winner_id=$1 ORDER BY e.year DESC,e.chat_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []election.Award{}
	for rows.Next() {
		var a election.Award
		var msg int64
		var topic *int64
		var candidates, counts []byte
		if err := rows.Scan(&a.Year, &a.ChatID, &a.ChatTitle, &msg, &topic, &candidates, &counts); err != nil {
			return nil, err
		}
		a.PollURL = common.TelegramMessageURL(a.ChatID, &msg, topic)
		var people []election.Candidate
		var votes []int
		if err := json.Unmarshal(candidates, &people); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(counts, &votes); err != nil {
			return nil, err
		}
		for i, p := range people {
			if p.UserID == userID && i < len(votes) {
				a.Votes = votes[i]
			}
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
