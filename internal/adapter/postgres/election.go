package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/platform/common"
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
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT `+ballotColumns+` FROM annual_election WHERE NOT finished ORDER BY deadline`)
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
func (r *ElectionRepository) Sent(ctx context.Context, b election.Ballot) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE annual_election SET poll_id=$4,message_id=$5,deadline=$6 WHERE chat_id=$1 AND year=$2 AND round=$3 AND poll_id IS NULL`, b.ChatID, b.Year, b.Round, b.PollID, b.MessageID, b.Deadline)
	return err
}
func (r *ElectionRepository) FindByPollID(ctx context.Context, id string) (*election.Ballot, error) {
	return scanBallot(executor(ctx, r.pool).QueryRow(ctx, `SELECT `+ballotColumns+` FROM annual_election WHERE poll_id=$1`, id))
}

func (r *ElectionRepository) CloseBallot(ctx context.Context, pollID string, counts []int) (bool, error) {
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
	return claimOnce(ctx, executor(ctx, r.pool), `UPDATE annual_election
		SET counts=$2,closed=true,last_update_id=9223372036854775807
		WHERE poll_id=$1 AND NOT finished AND NOT closed
		AND jsonb_array_length(candidates)=jsonb_array_length($2::jsonb)`, pollID, data)
}

func (r *ElectionRepository) Finish(ctx context.Context, b election.Ballot) (bool, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE annual_election SET finished=true,winner_id=$4 WHERE chat_id=$1 AND year=$2 AND round=$3 AND NOT finished`, b.ChatID, b.Year, b.Round, b.WinnerID)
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
