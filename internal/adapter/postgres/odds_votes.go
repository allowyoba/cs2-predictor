package postgres

import (
	"context"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"github.com/jackc/pgx/v5"
	"time"
)

func (r *ChatRepository) OddsLeaderboardPeriod(ctx context.Context, id common.ChatID, p scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	return NewOddsRepository(r.pool).OddsLeaderboardPeriod(ctx, id, p)
}
func (r *OddsRepository) SaveOddsVote(ctx context.Context, chat common.ChatID, v prediction.Vote) error {
	return r.saveOddsVote(ctx, chat, v, nil)
}

func newerTelegramUpdate(incoming, stored *int64) bool {
	return incoming != nil && stored != nil && *incoming > *stored
}

func checkOddsEligibility(ctx context.Context, ex dbtx, chat common.ChatID, v prediction.Vote, replay bool) error {
	var eligible bool
	err := ex.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM match_poll p JOIN telegram_chat c ON c.id=p.chat_id JOIN poll_odds_policy op ON op.poll_id=p.id JOIN poll_odds_snapshot os ON os.poll_id=p.id JOIN esport_match m ON m.id=p.match_id JOIN poll_option_odds o ON o.poll_id=p.id AND o.option_index=$3 WHERE p.id=$1 AND p.chat_id=$2 AND c.active
 AND (p.status='OPEN' OR ($5 AND p.status='CLOSED' AND p.bot_managed_deadline
 AND LEAST(p.closes_at,m.actual_started_at)<=now()))
 AND op.mode='SEPARATE' AND op.state='READY' AND `+completeSeriesOptions+` AND os.observed_at<=$4 AND p.closes_at>$4 AND m.scheduled_at=p.closes_at AND (m.status='NOT_STARTED' OR ($5 AND m.status IN ('RUNNING','FINISHED') AND m.actual_started_at IS NOT NULL))
 AND COALESCE(m.actual_started_at,m.scheduled_at)>$4 AND m.series_kind=os.format_kind AND m.series_size=os.format_size AND EXISTS(SELECT 1 FROM match_team t WHERE t.match_id=m.id AND t.position=1 AND t.team_id=p.first_team_id) AND EXISTS(SELECT 1 FROM match_team t WHERE t.match_id=m.id AND t.position=2 AND t.team_id=p.second_team_id))`, v.PollID.Value, chat.Value, v.OptionIndex, v.VotedAt, replay).Scan(&eligible)
	if err != nil {
		return err
	}
	if !eligible {
		return prediction.ErrOddsContestClosed
	}
	return nil
}

func (r *OddsRepository) saveOddsVote(ctx context.Context, chat common.ChatID, v prediction.Vote, updateID *int64) error {
	var superseded bool
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		// Serialize vote changes and closure without blocking the next receipt’s foreign key check.
		if _, err := ex.Exec(ctx, `SELECT id FROM match_poll WHERE id=$1 FOR NO KEY UPDATE`, v.PollID.Value); err != nil {
			return err
		}
		if err := checkOddsEligibility(ctx, ex, chat, v, updateID != nil); err != nil {
			return err
		}
		// A delayed callback can still be the last valid choice after a kickoff correction.
		var last time.Time
		var option int
		var previousID *int64
		err := ex.QueryRow(ctx, `SELECT voted_at,option_index,telegram_update_id FROM odds_prediction_vote WHERE poll_id=$1 AND user_id=$2`, v.PollID.Value, v.UserID.Value).Scan(&last, &option, &previousID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		at := v.VotedAt.Truncate(time.Microsecond)
		// Timestamps define eligibility. Only compare Telegram IDs within the same instant.
		if at.Equal(last) && !newerTelegramUpdate(updateID, previousID) {
			superseded = option != v.OptionIndex
			return nil
		}
		if !last.IsZero() && !at.Equal(last) {
			if at.Before(last) {
				superseded = true
				last, option, previousID = at, v.OptionIndex, updateID
			}
			if _, err = ex.Exec(ctx, `INSERT INTO odds_vote_revision(poll_id,user_id,voted_at,option_index,telegram_update_id)
 VALUES ($1,$2,$3,$4,$5) ON CONFLICT (poll_id,user_id,voted_at) DO UPDATE
 SET option_index=excluded.option_index,telegram_update_id=excluded.telegram_update_id
 WHERE odds_vote_revision.telegram_update_id<excluded.telegram_update_id`, v.PollID.Value, v.UserID.Value, last, option, previousID); err != nil {
				return err
			}
			if superseded {
				return nil
			}
		}
		if _, err := ex.Exec(ctx, `INSERT INTO telegram_user(id,username,display_name,created_at,updated_at) VALUES($1,$2,$3,now(),now()) ON CONFLICT(id) DO UPDATE SET username=excluded.username,display_name=excluded.display_name,updated_at=now()`, v.UserID.Value, v.Username, v.DisplayName); err != nil {
			return err
		}
		_, err = ex.Exec(ctx, `INSERT INTO odds_prediction_vote(poll_id,user_id,option_index,voted_at,telegram_update_id) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(poll_id,user_id) DO UPDATE SET option_index=excluded.option_index,voted_at=excluded.voted_at,telegram_update_id=excluded.telegram_update_id`, v.PollID.Value, v.UserID.Value, v.OptionIndex, at, updateID)
		return err
	})
	if err == nil && superseded {
		return prediction.ErrOddsVoteSuperseded
	}
	return err
}
func (r *OddsRepository) OddsNoticeState(ctx context.Context, id common.PollID) (string, *int64, error) {
	var state string
	var msg *int64
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT state,notice_message_id FROM poll_odds_policy WHERE poll_id=$1`, id.Value).Scan(&state, &msg)
	return state, msg, err
}
func (r *OddsRepository) MarkOddsNotice(ctx context.Context, id common.PollID, msg int64) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE poll_odds_policy SET notice_message_id=$2 WHERE poll_id=$1 AND notice_message_id IS NULL`, id.Value, msg)
	return err
}

func (r *OddsRepository) FindPoll(ctx context.Context, id common.PollID) (*prediction.Poll, error) {
	return NewPredictionRepository(r.pool).FindPoll(ctx, id)
}

func (r *OddsRepository) ActiveOddsContests(ctx context.Context, id common.ChatID) ([]prediction.Poll, error) {
	return NewPredictionRepository(r.pool).queryPolls(ctx, ` WHERE p.chat_id=$1 AND p.status='OPEN' AND p.closes_at>now() AND op.mode='SEPARATE' AND op.state='READY' AND EXISTS(SELECT 1 FROM esport_match m WHERE m.id=p.match_id AND m.status='NOT_STARTED' AND m.scheduled_at=p.closes_at) ORDER BY p.closes_at,p.id`, id.Value)
}

func (r *OddsRepository) ActiveOddsContestsAll(ctx context.Context) ([]prediction.Poll, error) {
	return NewPredictionRepository(r.pool).queryPolls(ctx, ` WHERE p.status='OPEN' AND p.closes_at>now() AND op.mode='SEPARATE' AND op.state='READY' AND EXISTS(SELECT 1 FROM telegram_chat c WHERE c.id=p.chat_id AND c.active) AND EXISTS(SELECT 1 FROM esport_match m WHERE m.id=p.match_id AND m.status='NOT_STARTED' AND m.scheduled_at=p.closes_at) ORDER BY p.closes_at,p.id`)
}
