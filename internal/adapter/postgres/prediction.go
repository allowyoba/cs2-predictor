package postgres

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

// PredictionRepository implements prediction.Repository against match_poll,
// poll_option, and prediction_vote. Poll options are write-once: SavePoll
// only inserts them the first time a poll is saved (if none exist yet for
// that poll id), never updates them on subsequent saves.
type PredictionRepository struct {
	// OnSaved runs inside the poll transaction.
	OnSaved      func(context.Context, prediction.Poll) error
	ReminderLead time.Duration
	pool         *pgxpool.Pool
}

func NewPredictionRepository(pool *pgxpool.Pool) *PredictionRepository {
	return &PredictionRepository{pool: pool}
}

// nullIfEmpty keeps an absent broadcast as SQL NULL rather than an empty
// string, so "no stream was shown" and "a stream was shown" stay distinct
// in the column itself.
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (r *PredictionRepository) scanPoll(ctx context.Context, row pgx.Row) (*prediction.Poll, error) {
	var p prediction.Poll
	var fixture, bookmaker, formatKind *string
	var formatSize *int
	var observedAt, trainedBefore *time.Time
	var chatVal int64
	var firstTeamVal, secondTeamVal *uuid.UUID
	if err := row.Scan(&p.ID.Value, &chatVal, &p.MatchID.Value, &p.TopicID, &p.TelegramPollID, &p.TelegramMessageID, &p.Status, &p.ClosesAt, &firstTeamVal, &secondTeamVal, &p.StreamURL, &fixture, &bookmaker, &formatKind, &formatSize, &observedAt, &trainedBefore, &p.OddsMode, &p.PointsMode, &p.BotManagedDeadline, &p.TelegramMessageMissing); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	p.Odds = pollOdds(fixture, bookmaker, formatKind, formatSize, observedAt, trainedBefore)
	p.ChatID = common.ChatID{Value: chatVal}
	applyPollTeamAnchor(&p, firstTeamVal, secondTeamVal)

	optRows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT o.option_index, o.first_score, o.second_score, r.price_cents, COALESCE(o.telegram_persistent_id,'') FROM poll_option o LEFT JOIN poll_option_odds r USING(poll_id,option_index) WHERE o.poll_id = $1 ORDER BY o.option_index`, p.ID.Value)
	if err != nil {
		return nil, err
	}
	defer optRows.Close()
	for optRows.Next() {
		var o prediction.Option
		var price *int
		if err := optRows.Scan(&o.Index, &o.Score.First, &o.Score.Second, &price, &o.PersistentID); err != nil {
			return nil, err
		}
		p.Options = append(p.Options, o)
		if p.Odds != nil && price != nil {
			p.Odds.Prices[o.Score.String()] = *price
		}
	}
	return &p, optRows.Err()
}

const pollSelect = `SELECT p.id, chat_id, match_id, topic_id, telegram_poll_id, telegram_message_id, status, closes_at, first_team_id, second_team_id, coalesce(stream_url, ''), os.fixture_id, os.bookmaker, os.format_kind, os.format_size, os.observed_at, os.trained_before, COALESCE(op.mode,''), p.points_mode, p.bot_managed_deadline,p.telegram_message_missing FROM match_poll p LEFT JOIN poll_odds_snapshot os ON os.poll_id=p.id LEFT JOIN poll_odds_policy op ON op.poll_id=p.id`

// applyPollTeamAnchor sets Poll's team anchor from two nullable scanned
// columns — nil (an older poll, saved before this anchor existed) leaves
// both fields at their zero value, which Settle treats as "no anchor,
// score as before".
func applyPollTeamAnchor(p *prediction.Poll, firstTeamVal, secondTeamVal *uuid.UUID) {
	if firstTeamVal != nil {
		p.FirstTeamID = common.TeamID{Value: *firstTeamVal}
	}
	if secondTeamVal != nil {
		p.SecondTeamID = common.TeamID{Value: *secondTeamVal}
	}
}

func (r *PredictionRepository) FindPoll(ctx context.Context, id common.PollID) (*prediction.Poll, error) {
	return r.scanPoll(ctx, executor(ctx, r.pool).QueryRow(ctx, pollSelect+` WHERE id = $1`, id.Value))
}

func (r *PredictionRepository) FindByTelegramPollID(ctx context.Context, telegramPollID string) (*prediction.Poll, error) {
	return r.scanPoll(ctx, executor(ctx, r.pool).QueryRow(ctx, pollSelect+` WHERE telegram_poll_id = $1`, telegramPollID))
}

func (r *PredictionRepository) FindByMatchAndChat(ctx context.Context, matchID common.MatchID, chatID common.ChatID) (*prediction.Poll, error) {
	return r.scanPoll(ctx, executor(ctx, r.pool).QueryRow(ctx, pollSelect+` WHERE match_id = $1 AND chat_id = $2`, matchID.Value, chatID.Value))
}

func (r *PredictionRepository) PublishedPollLinksForChat(ctx context.Context, matchIDs []common.MatchID, chatID common.ChatID) ([]prediction.PublishedPollLink, error) {
	if len(matchIDs) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, len(matchIDs))
	for i, id := range matchIDs {
		ids[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT match_id,status,closes_at,telegram_message_id,topic_id,first_team_id,second_team_id
		FROM match_poll WHERE match_id=ANY($1) AND chat_id=$2
		AND telegram_message_id IS NOT NULL AND NOT telegram_message_missing AND status<>'CANCELLED'`, ids, chatID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []prediction.PublishedPollLink
	for rows.Next() {
		var poll prediction.PublishedPollLink
		var first, second *uuid.UUID
		if err := rows.Scan(&poll.MatchID.Value, &poll.Status, &poll.ClosesAt, &poll.MessageID, &poll.TopicID, &first, &second); err != nil {
			return nil, err
		}
		if first != nil {
			poll.FirstTeamID.Value = *first
		}
		if second != nil {
			poll.SecondTeamID.Value = *second
		}
		out = append(out, poll)
	}
	return out, rows.Err()
}

// queryPolls fetches every matching poll row in one query, then every
// option for all of them in a second query (WHERE poll_id = ANY(...)) and
// merges them in Go: two round trips total regardless of how many polls
// match.
func (r *PredictionRepository) queryPolls(ctx context.Context, query string, args ...any) ([]prediction.Poll, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, pollSelect+query, args...)
	if err != nil {
		return nil, err
	}
	polls := make([]prediction.Poll, 0)
	byID := map[uuid.UUID]*prediction.Poll{}
	for rows.Next() {
		var p prediction.Poll
		var fixture, bookmaker, formatKind *string
		var formatSize *int
		var observedAt, trainedBefore *time.Time
		var chatVal int64
		var firstTeamVal, secondTeamVal *uuid.UUID
		if err := rows.Scan(&p.ID.Value, &chatVal, &p.MatchID.Value, &p.TopicID, &p.TelegramPollID, &p.TelegramMessageID, &p.Status, &p.ClosesAt, &firstTeamVal, &secondTeamVal, &p.StreamURL, &fixture, &bookmaker, &formatKind, &formatSize, &observedAt, &trainedBefore, &p.OddsMode, &p.PointsMode, &p.BotManagedDeadline, &p.TelegramMessageMissing); err != nil {
			rows.Close()
			return nil, err
		}
		p.Odds = pollOdds(fixture, bookmaker, formatKind, formatSize, observedAt, trainedBefore)
		p.ChatID = common.ChatID{Value: chatVal}
		applyPollTeamAnchor(&p, firstTeamVal, secondTeamVal)
		polls = append(polls, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(polls) == 0 {
		return polls, nil
	}

	ids := make([]uuid.UUID, len(polls))
	for i := range polls {
		ids[i] = polls[i].ID.Value
		byID[polls[i].ID.Value] = &polls[i]
	}

	optRows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT o.poll_id, o.option_index, o.first_score, o.second_score, r.price_cents, COALESCE(o.telegram_persistent_id,'') FROM poll_option o LEFT JOIN poll_option_odds r USING(poll_id,option_index)
 WHERE o.poll_id = ANY($1) ORDER BY o.poll_id, o.option_index`, ids)
	if err != nil {
		return nil, err
	}
	defer optRows.Close()
	for optRows.Next() {
		var pollID uuid.UUID
		var o prediction.Option
		var price *int
		if err := optRows.Scan(&pollID, &o.Index, &o.Score.First, &o.Score.Second, &price, &o.PersistentID); err != nil {
			return nil, err
		}
		if p, ok := byID[pollID]; ok {
			p.Options = append(p.Options, o)
			if p.Odds != nil && price != nil {
				p.Odds.Prices[o.Score.String()] = *price
			}
		}
	}
	if err := optRows.Err(); err != nil {
		return nil, err
	}
	return polls, nil
}

func (r *PredictionRepository) PollIDsForReschedule(ctx context.Context, matchID common.MatchID, closesAt, now time.Time) ([]common.PollID, error) {
	return r.queryPollIDs(ctx, `
		WHERE match_id = $1 AND status = 'OPEN' AND closes_at <> $2
		AND ((telegram_poll_id IS NULL AND telegram_message_id IS NULL) OR (bot_managed_deadline AND closes_at > $3))
		ORDER BY id`, matchID.Value, closesAt, now)
}

func (r *PredictionRepository) PollsForMatch(ctx context.Context, matchID common.MatchID) ([]prediction.Poll, error) {
	return r.queryPolls(ctx, ` WHERE match_id = $1`, matchID.Value)
}

func (r *PredictionRepository) PollIDsForMatchClosure(ctx context.Context, matchID common.MatchID, includeClosed bool) ([]common.PollID, error) {
	return r.queryPollIDs(ctx, `WHERE match_id = $1 AND (status = 'OPEN' OR ($2 AND status = 'CLOSED')) ORDER BY id`,
		matchID.Value, includeClosed)
}

func (r *PredictionRepository) OpenPollIDsDue(ctx context.Context, at time.Time) ([]common.PollID, error) {
	return r.queryPollIDs(ctx, `WHERE status = 'OPEN' AND closes_at <= $1 ORDER BY closes_at, id`, at)
}

func (r *PredictionRepository) queryPollIDs(ctx context.Context, clause string, args ...any) ([]common.PollID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT id FROM match_poll `+clause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []common.PollID
	for rows.Next() {
		var id common.PollID
		if err := rows.Scan(&id.Value); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Check only the candidate's match. A self-join can scan all open polls before LIMIT.
const reminderCandidate = ` AND (NOT p.bot_managed_deadline OR p.telegram_message_id>0 AND EXISTS (
 SELECT 1 FROM esport_match m
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 ` + currentMatchJoins + `
 WHERE m.id=p.match_id` + currentMatchConditions + visiblePollSubscription + `))`

func (r *PredictionRepository) PollsAwaitingReminder(ctx context.Context, now, closingBefore time.Time, limit int) ([]prediction.ReminderPoll, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT id, chat_id, match_id, closes_at FROM match_poll p
		WHERE status = 'OPEN' AND reminded_at IS NULL AND telegram_poll_id IS NOT NULL
		AND closes_at > $2 AND closes_at <= $1`+reminderCandidate+` ORDER BY closes_at, id LIMIT $3`,
		closingBefore, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (prediction.ReminderPoll, error) {
		var poll prediction.ReminderPoll
		err := row.Scan(&poll.ID.Value, &poll.ChatID.Value, &poll.MatchID.Value, &poll.ClosesAt)
		return poll, err
	})
}

func (r *PredictionRepository) ClaimReminder(ctx context.Context, pollID common.PollID, closesAt, now time.Time) (bool, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		UPDATE match_poll p SET reminded_at = $2
		WHERE id = $1 AND closes_at = $3 AND closes_at > $2 AND status = 'OPEN'
		AND reminded_at IS NULL AND telegram_poll_id IS NOT NULL`+reminderCandidate, pollID.Value, now, closesAt)
	return tag.RowsAffected() == 1, err
}

// PollReminderTarget returns the active group and current deadline only while the recipient can still vote.
func (r *PredictionRepository) PollReminderTarget(ctx context.Context, pollID common.PollID, user common.UserID, now, latest, queuedAt time.Time) (prediction.ReminderTarget, error) {
	var target prediction.ReminderTarget
	var msg, topic *int64
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT p.closes_at,p.chat_id,p.telegram_message_id,p.topic_id,c.title,`+pollTeamNames+
		currentPollJoins+noRecordedVote+`
		AND p.id=$3 AND p.closes_at<=$4 AND p.reminded_at<=$6
		AND (NOT p.bot_managed_deadline OR p.telegram_message_id>0`+visiblePollSubscription+`)
		AND EXISTS (SELECT 1 FROM notification_preference np
			WHERE np.scope='user' AND np.subject_id=$1 AND np.kind=$5 AND np.enabled)
	`+reminderTeamFilter("$1", "p.id"), user.Value, now, pollID.Value, latest, string(common.NotifyPollReminders), queuedAt).
		Scan(&target.ClosesAt, &target.ChatID.Value, &msg, &topic, &target.ChatTitle, &target.FirstTeam, &target.SecondTeam)
	if errors.Is(err, pgx.ErrNoRows) {
		return prediction.ReminderTarget{}, nil
	}
	if err != nil {
		return prediction.ReminderTarget{}, err
	}
	target.Link = common.TelegramMessageURL(target.ChatID.Value, msg, topic)
	return target, nil
}

// ChatParticipants lists everyone who has voted in this chat since the
// given time. Telegram gives a bot no member list, so recent participation
// is the only available notion of "the people who play here".
func (r *PredictionRepository) ChatParticipants(ctx context.Context, chatID common.ChatID, since time.Time) ([]common.UserID, error) {
	return r.queryChatParticipants(ctx, "", chatID.Value, since)
}

func (r *PredictionRepository) PendingReminderParticipants(ctx context.Context, chatID common.ChatID, pollID common.PollID, since time.Time) ([]common.UserID, error) {
	return r.queryChatParticipants(ctx, `
		JOIN match_poll p ON p.id=$3 AND p.chat_id=$1 AND p.status='OPEN'
		WHERE NOT EXISTS (SELECT 1 FROM prediction_vote current_vote WHERE current_vote.poll_id=p.id AND current_vote.user_id=v.user_id)
		  AND NOT EXISTS (SELECT 1 FROM early_telegram_vote ev WHERE ev.telegram_poll_id=p.telegram_poll_id AND ev.user_id=v.user_id)`+
		reminderTeamFilter("v.user_id", "p.id"), chatID.Value, since, pollID.Value)
}

func (r *PredictionRepository) queryChatParticipants(ctx context.Context, condition string, args ...any) ([]common.UserID, error) {
	// Apply per-player filters once, after the indexed lookup of this chat's votes.
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT v.user_id FROM (
		    SELECT DISTINCT user_id
		      FROM prediction_vote
		     WHERE poll_id = ANY(ARRAY(SELECT id FROM match_poll WHERE chat_id=$1))
		       AND voted_at >= $2
		) v`+condition, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.UserID
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, common.UserID{Value: id})
	}
	return out, rows.Err()
}

// MarkPollStreamAnnounced records the broadcast link a chat has been given
// for this poll, so a retry of the same closure can't post it twice.
func (r *PredictionRepository) MarkPollStreamAnnounced(ctx context.Context, pollID common.PollID, streamURL string) error {
	ex := executor(ctx, r.pool)
	_, err := ex.Exec(ctx, `UPDATE match_poll SET stream_url=$2, updated_at=now() WHERE id=$1`, pollID.Value, streamURL)
	return err
}

func (r *PredictionRepository) SavePoll(ctx context.Context, p prediction.Poll) (prediction.Poll, error) {
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		if err := r.savePoll(ctx, &p); err != nil {
			return err
		}
		if p.TelegramPollID != nil {
			if err := lockTelegramPollID(ctx, executor(ctx, r.pool), *p.TelegramPollID); err != nil {
				return err
			}
		}
		if r.OnSaved != nil {
			return r.OnSaved(ctx, p)
		}
		return nil
	})
	return p, err
}
func (r *PredictionRepository) savePoll(ctx context.Context, p *prediction.Poll) error {
	ex := executor(ctx, r.pool)
	// first_team_id/second_team_id are deliberately absent from the ON
	// CONFLICT clause — like poll_option, they're write-once: the anchor
	// this poll was created with must never change on a later save (e.g.
	// the one that fills in TelegramMessageID right after sending).
	var firstTeamVal, secondTeamVal *uuid.UUID
	if p.FirstTeamID != (common.TeamID{}) {
		firstTeamVal = &p.FirstTeamID.Value
	}
	if p.SecondTeamID != (common.TeamID{}) {
		secondTeamVal = &p.SecondTeamID.Value
	}
	err := ex.QueryRow(ctx,
		`INSERT INTO match_poll(id, chat_id, match_id, topic_id, telegram_poll_id, telegram_message_id, status, closes_at, first_team_id, second_team_id, stream_url, points_mode, bot_managed_deadline, created_at, updated_at, published_at, telegram_message_missing)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11, (SELECT `+effectivePointsMode+` FROM telegram_chat c,esport_match m WHERE c.id=$2 AND m.id=$3), $12, now(), now(), CASE WHEN $6::bigint IS NOT NULL THEN clock_timestamp() END,$14)
		 ON CONFLICT (id) DO UPDATE SET topic_id=excluded.topic_id, telegram_poll_id=excluded.telegram_poll_id,
		   telegram_message_missing=excluded.telegram_message_missing OR (match_poll.telegram_message_missing AND match_poll.telegram_message_id IS NOT DISTINCT FROM excluded.telegram_message_id),
     telegram_message_id=excluded.telegram_message_id, status=excluded.status, closes_at=excluded.closes_at,
     published_at=CASE WHEN match_poll.telegram_message_id IS NULL AND match_poll.telegram_poll_id IS NULL
          THEN COALESCE(match_poll.published_at,excluded.published_at) ELSE match_poll.published_at END,
		   stream_url=COALESCE(excluded.stream_url,match_poll.stream_url), bot_managed_deadline=excluded.bot_managed_deadline,
		   reminded_at=CASE WHEN $13::bigint > 0 AND excluded.status='OPEN' AND excluded.closes_at > match_poll.closes_at
		       AND excluded.closes_at > match_poll.reminded_at + ($13 * interval '1 microsecond')
		       THEN NULL ELSE match_poll.reminded_at END, updated_at=now()
		 RETURNING points_mode,telegram_message_missing`,
		p.ID.Value, p.ChatID.Value, p.MatchID.Value, p.TopicID, p.TelegramPollID, p.TelegramMessageID, p.Status, p.ClosesAt,
		firstTeamVal, secondTeamVal, nullIfEmpty(p.StreamURL), p.BotManagedDeadline, r.ReminderLead.Microseconds()*2, p.TelegramMessageMissing).Scan(&p.PointsMode, &p.TelegramMessageMissing)
	if err != nil {
		return err
	}

	var existingOptions, bound int
	if err := ex.QueryRow(ctx, `SELECT count(*),count(telegram_persistent_id) FROM poll_option WHERE poll_id=$1`, p.ID.Value).Scan(&existingOptions, &bound); err != nil {
		return err
	}
	if existingOptions > 0 {
		if bound == 0 && p.TelegramPollID != nil {
			return bindOptionIDs(ctx, ex, *p)
		}
		return nil
	}
	if err := insertPollOptions(ctx, ex, *p); err != nil {
		return err
	}
	if p.OddsMode != "" {
		lockAt := p.ClosesAt.Add(-time.Hour)
		state := "WAITING"
		if p.OddsMode == prediction.OddsInstant || p.OddsMode == prediction.OddsWait || p.OddsFinal {
			state = "FALLBACK"
			if p.Odds != nil {
				state = "READY"
			}
		}
		if _, err := ex.Exec(ctx, `INSERT INTO poll_odds_policy(poll_id,mode,state,lock_at) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, p.ID.Value, p.OddsMode, state, lockAt); err != nil {
			return err
		}
	}
	return r.savePollOdds(ctx, *p)
}

func insertPollOptions(ctx context.Context, ex dbtx, poll prediction.Poll) error {
	if poll.OddsMode == prediction.OddsInstant && poll.Odds != nil {
		return errors.New("instant quote requires publication lock")
	}
	indexes, first, second := make([]int, len(poll.Options)), make([]int, len(poll.Options)), make([]int, len(poll.Options))
	ids := make([]string, len(poll.Options))
	for i, o := range poll.Options {
		indexes[i], first[i], second[i], ids[i] = o.Index, o.Score.First, o.Score.Second, o.PersistentID
	}
	_, err := ex.Exec(ctx, `INSERT INTO poll_option(poll_id,option_index,first_score,second_score,telegram_persistent_id)
 SELECT $1,idx,a,b,NULLIF(pid,'') FROM unnest($2::integer[],$3::integer[],$4::integer[],$5::text[]) AS o(idx,a,b,pid)`, poll.ID.Value, indexes, first, second, ids)
	return err
}

func bindOptionIDs(ctx context.Context, ex dbtx, poll prediction.Poll) error {
	if len(poll.Options) == 0 || poll.Options[0].PersistentID == "" {
		return nil
	}
	indexes := make([]int, len(poll.Options))
	ids := make([]string, len(poll.Options))
	for i, o := range poll.Options {
		if o.PersistentID == "" {
			return nil
		}
		indexes[i], ids[i] = o.Index, o.PersistentID
	}
	_, err := ex.Exec(ctx, `UPDATE poll_option o SET telegram_persistent_id=v.pid
 FROM unnest($2::integer[],$3::text[]) AS v(idx,pid)
 WHERE o.poll_id=$1 AND o.option_index=v.idx AND o.telegram_persistent_id IS NULL`, poll.ID.Value, indexes, ids)
	return err
}

func (r *PredictionRepository) Votes(ctx context.Context, pollID common.PollID) ([]prediction.Vote, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT v.user_id, v.option_index, v.voted_at, u.username, u.display_name
		 FROM prediction_vote v LEFT JOIN telegram_user u ON u.id = v.user_id WHERE v.poll_id = $1`, pollID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []prediction.Vote
	for rows.Next() {
		var v prediction.Vote
		var userVal int64
		var displayName *string
		if err := rows.Scan(&userVal, &v.OptionIndex, &v.VotedAt, &v.Username, &displayName); err != nil {
			return nil, err
		}
		v.PollID = pollID
		v.UserID = common.UserID{Value: userVal}
		if displayName != nil {
			v.DisplayName = *displayName
		} else {
			// Synthesized fallback: user row missing, use a default display
			// name WITHOUT persisting it.
			v.DisplayName = "Telegram user " + v.UserID.String()
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// A lower ID can restart voting once older deliveries can no longer be replayed by Telegram.
func (r *PredictionRepository) AcceptTelegramVote(ctx context.Context, pollID common.PollID, userID common.UserID, updateID int64) (bool, error) {
	return claimOnce(ctx, executor(ctx, r.pool), `
		INSERT INTO telegram_vote_watermark(poll_id, user_id, update_id) VALUES ($1, $2, $3)
		ON CONFLICT (poll_id, user_id) DO UPDATE SET update_id=excluded.update_id
		WHERE telegram_vote_watermark.update_id < excluded.update_id
		   OR (telegram_vote_watermark.update_id > excluded.update_id
		       AND telegram_vote_watermark.observed_at <= now() - interval '48 hours')`, pollID.Value, userID.Value, updateID)
}

func (r *PredictionRepository) SaveVote(ctx context.Context, v prediction.Vote) error {
	ex := executor(ctx, r.pool)
	_, err := ex.Exec(ctx,
		`WITH voter AS (
    INSERT INTO telegram_user(id, username, display_name, created_at, updated_at)
    VALUES ($2, $5, $6, now(), now())
    ON CONFLICT (id) DO UPDATE SET username=excluded.username, display_name=excluded.display_name, updated_at=now()
    RETURNING id
 )
 INSERT INTO prediction_vote(poll_id, user_id, option_index, voted_at)
 SELECT $1,id,$3,$4 FROM voter
 ON CONFLICT (poll_id,user_id) DO UPDATE SET option_index=excluded.option_index, voted_at=excluded.voted_at`,
		v.PollID.Value, v.UserID.Value, v.OptionIndex, v.VotedAt, v.Username, v.DisplayName)
	return err
}

func (r *PredictionRepository) RemoveVote(ctx context.Context, pollID common.PollID, userID common.UserID) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `DELETE FROM prediction_vote WHERE poll_id = $1 AND user_id = $2`, pollID.Value, userID.Value)
	return err
}

func (r *PredictionRepository) PolledChats(ctx context.Context, event common.EventID) ([]common.ChatID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT DISTINCT p.chat_id FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE m.event_id=$1`, event.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.ChatID
	for rows.Next() {
		var id common.ChatID
		if err := rows.Scan(&id.Value); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func pollOdds(fixture, bookmaker, kind *string, size *int, observedAt, trainedBefore *time.Time) *prediction.OddsSnapshot {
	if fixture == nil {
		return nil
	}
	q := &prediction.OddsSnapshot{FixtureID: *fixture, Bookmaker: *bookmaker, FormatKind: competition.SeriesKind(*kind), FormatSize: *size, TrainedBefore: trainedBefore, Prices: map[string]int{}}
	if observedAt != nil {
		q.ObservedAt = *observedAt
	}
	return q
}
func (r *PredictionRepository) savePollOdds(ctx context.Context, p prediction.Poll) error {
	if p.Odds == nil {
		return nil
	}
	ex := executor(ctx, r.pool)
	tag, err := ex.Exec(ctx, `INSERT INTO poll_odds_snapshot(poll_id,fixture_id,bookmaker,format_kind,format_size,observed_at,trained_before) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(poll_id) DO NOTHING`, p.ID.Value, p.Odds.FixtureID, p.Odds.Bookmaker, p.Odds.FormatKind, p.Odds.FormatSize, oddsObservedAt(p.Odds), p.Odds.TrainedBefore)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if p.Odds.IsInternal() && p.Odds.TrainedBefore != nil && len(p.Odds.Probabilities) > 0 {
		snapshot := oddsmodel.Snapshot{Version: strings.TrimPrefix(p.Odds.Bookmaker, prediction.InternalOddsSourcePrefix), TrainedBefore: *p.Odds.TrainedBefore, Probabilities: p.Odds.Probabilities}
		if _, err := NewOddsRepository(r.pool).SaveInternalOddsSnapshot(ctx, p.ID, snapshot); err != nil {
			return err
		}
	}
	for _, option := range p.Options {
		if _, err := ex.Exec(ctx, `INSERT INTO poll_option_odds(poll_id,option_index,price_cents) VALUES($1,$2,$3)`, p.ID.Value, option.Index, p.Odds.Prices[option.Score.String()]); err != nil {
			return err
		}
	}
	return nil
}

func oddsObservedAt(q *prediction.OddsSnapshot) *time.Time {
	if q.ObservedAt.IsZero() {
		return nil
	}
	return &q.ObservedAt
}

// WithPollLock serializes updates with stopPoll, which cannot be undone.
func (r *PredictionRepository) WithPollLock(ctx context.Context, id common.PollID, fn func(context.Context) error) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		if _, err := executor(ctx, r.pool).Exec(ctx, "SELECT id FROM match_poll WHERE id=$1 FOR UPDATE", id.Value); err != nil {
			return err
		}
		return fn(ctx)
	})
}

func (r *PredictionRepository) MatchAllowsVoting(ctx context.Context, id common.MatchID, at time.Time) (bool, error) {
	var allowed bool
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT status IN ('NOT_STARTED','POSTPONED')
		AND (actual_started_at IS NULL OR actual_started_at > $2) FROM esport_match WHERE id=$1`, id.Value, at).Scan(&allowed)
	return allowed, err
}

func (r *PredictionRepository) TrackVote(ctx context.Context, pollID common.PollID, user common.UserID, option *int, at time.Time) error {
	// A withdrawal may arrive for a user with no recorded vote.
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO prediction_vote_revision(poll_id,user_id,option_index,recorded_at)
		SELECT $1,id,$3,$4 FROM telegram_user WHERE id=$2`, pollID.Value, user.Value, option, at)
	return err
}

func (r *PredictionRepository) RestoreVotesAtCutoff(ctx context.Context, pollID common.PollID, cutoff time.Time) error {
	return r.WithPollLock(ctx, pollID, func(ctx context.Context) error {
		// Receipt time determines eligibility. The poll lock serializes accepted revisions,
		// including retries whose first receipt predates the previous update.
		_, err := executor(ctx, r.pool).Exec(ctx, `WITH latest AS (
			SELECT DISTINCT ON (user_id) user_id,option_index,recorded_at
			FROM prediction_vote_revision WHERE poll_id=$1 AND recorded_at<$2
			ORDER BY user_id,revision_id DESC
		), removed AS (
			DELETE FROM prediction_vote v WHERE v.poll_id=$1
			AND EXISTS (SELECT 1 FROM prediction_vote_revision r WHERE r.poll_id=$1 AND r.user_id=v.user_id)
			AND NOT EXISTS (SELECT 1 FROM latest l WHERE l.user_id=v.user_id AND l.option_index IS NOT NULL)
		)
		INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at)
		SELECT $1,user_id,option_index,recorded_at FROM latest WHERE option_index IS NOT NULL
		ON CONFLICT (poll_id,user_id) DO UPDATE SET option_index=excluded.option_index,voted_at=excluded.voted_at
		WHERE (prediction_vote.option_index,prediction_vote.voted_at)
		      IS DISTINCT FROM (excluded.option_index,excluded.voted_at)`, pollID.Value, cutoff)
		return err
	})
}
