package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const marketAudience = publicationAudience + `
, interested AS (
 SELECT m.*, a.chat_id, p.id poll_id, p.telegram_message_id,
        COALESCE(l.enabled,false) allow_late
 FROM fixtures m JOIN audience a ON a.id=m.id
 JOIN telegram_chat c ON c.id=a.chat_id AND c.active
 JOIN chat_enabled_game g ON g.chat_id=a.chat_id AND g.game_id=m.game_id
 JOIN notification_preference n ON n.scope='chat' AND n.subject_id=a.chat_id AND n.kind='market_odds' AND n.enabled
 LEFT JOIN notification_preference l ON l.scope='chat' AND l.subject_id=a.chat_id AND l.kind='market_late'
 LEFT JOIN event_topic et ON et.chat_id=a.chat_id AND et.event_id=m.event_id
 LEFT JOIN match_poll p ON p.match_id=m.id AND p.chat_id=a.chat_id
 WHERE ` + withinPollScope + ` AND (p.id IS NULL OR (p.status='OPEN' AND p.first_team_id=m.team_a AND p.second_team_id=m.team_b
 AND p.closes_at=m.scheduled_at AND p.topic_id IS NOT DISTINCT FROM COALESCE(et.topic_id,c.default_topic_id)))
)`

func (r *OddsRepository) marketWork(ctx context.Context, now time.Time) ([]prediction.OddsWork, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, marketAudience+`
 , candidates AS (
 SELECT DISTINCT i.id,i.team_a,i.team_b,i.series_kind,i.series_size,i.scheduled_at,
 CASE WHEN i.scheduled_at>$1::timestamptz+interval '6 hours' THEN 1 WHEN i.scheduled_at>$1::timestamptz+interval '3 hours' THEN 2 WHEN i.scheduled_at>$1::timestamptz+interval '1 hour' THEN 3 ELSE 4 END w
 FROM interested i LEFT JOIN poll_market_preview p ON p.poll_id=i.poll_id
 WHERE i.scheduled_at>$1::timestamptz+interval '1 minute'
 AND (i.telegram_message_id IS NULL OR (p.quote IS NULL AND p.allow_late AND i.allow_late))
 )
 SELECT c.id,c.w,false FROM candidates c LEFT JOIN market_odds_search s ON s.match_id=c.id
 WHERE s.match_id IS NULL OR s.bookmaker<>$2 OR s.first_team_id<>c.team_a OR s.second_team_id<>c.team_b
 OR s.series_kind<>c.series_kind OR s.series_size<>c.series_size OR s.scheduled_at<>c.scheduled_at
 OR (s.search_window<c.w AND (s.quote IS NULL OR c.w=4 OR (s.quote->>'observedAt')::timestamptz < $1::timestamptz - $3 * interval '1 second' ))
 ORDER BY c.scheduled_at,c.id LIMIT 64`, now, r.Bookmaker, prediction.MarketMaxAge.Seconds())
	if err != nil {
		return nil, err
	}
	return scanOddsWork(rows)
}

func freshMarket(q *prediction.OddsSnapshot, now time.Time) bool {
	return q != nil && !q.IsInternal() && !q.ObservedAt.After(now) && now.Sub(q.ObservedAt) <= prediction.MarketMaxAge
}

func marketQuoteValid(q *prediction.OddsSnapshot, poll prediction.Poll, bookmaker string) bool {
	return q != nil && !q.IsInternal() && !q.ObservedAt.IsZero() && q.ObservedAt.Before(poll.ClosesAt) && q.Bookmaker == bookmaker
}

// Freeze the same display on a send retry, even if the market has moved.
func (r *OddsRepository) FreezePreview(ctx context.Context, poll prediction.Poll, m competition.Match, late bool) (*prediction.OddsSnapshot, error) {
	if !r.preview || !m.ParticipantsKnown() || m.ScheduledAt == nil || poll.MatchID != m.ID || poll.FirstTeamID != m.FirstTeam.ID || poll.SecondTeamID != m.SecondTeam.ID || !poll.ClosesAt.Equal(*m.ScheduledAt) {
		return nil, nil
	}
	q, err := r.QuoteForMatch(ctx, m)
	if err != nil {
		return nil, err
	}
	var raw []byte
	if marketQuoteValid(q, poll, r.Bookmaker) {
		raw, err = json.Marshal(q)
		if err != nil {
			return nil, err
		}
	}
	_, err = executor(ctx, r.pool).Exec(ctx, `INSERT INTO poll_market_preview(poll_id,quote,allow_late,first_team_id,second_team_id,scheduled_at)
 SELECT id,$4::jsonb,$5,$6,$7,$8 FROM match_poll WHERE id=$1 AND chat_id=$2 AND match_id=$3 AND status='OPEN' AND closes_at>now()
 ON CONFLICT(poll_id) DO UPDATE SET quote=excluded.quote,allow_late=excluded.allow_late,
   first_team_id=excluded.first_team_id,second_team_id=excluded.second_team_id,scheduled_at=excluded.scheduled_at
 WHERE poll_market_preview.notice_message_id IS NULL AND (poll_market_preview.first_team_id<>excluded.first_team_id
 OR poll_market_preview.second_team_id<>excluded.second_team_id OR poll_market_preview.scheduled_at<>excluded.scheduled_at)`, poll.ID.Value, poll.ChatID.Value, m.ID.Value, raw, late, poll.FirstTeamID.Value, poll.SecondTeamID.Value, poll.ClosesAt)
	if err != nil {
		return nil, err
	}
	frozen, _, err := r.MarketPreview(ctx, poll.ID)
	return frozen, err
}

func (r *OddsRepository) MarketPreview(ctx context.Context, id common.PollID) (*prediction.OddsSnapshot, *int64, error) {
	var q *prediction.OddsSnapshot
	var sent *int64
	err := executor(ctx, r.pool).QueryRow(ctx, "SELECT quote,notice_message_id FROM poll_market_preview WHERE poll_id=$1", id.Value).Scan(&q, &sent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	return q, sent, err
}

func (r *OddsRepository) PendingMarketNotice(ctx context.Context, id common.PollID, now time.Time) (*prediction.OddsSnapshot, error) {
	var q *prediction.OddsSnapshot
	err := executor(ctx, r.pool).QueryRow(ctx, marketAudience+`
 SELECT p.quote FROM interested i JOIN poll_market_preview p ON p.poll_id=i.poll_id
 WHERE p.poll_id=$2 AND p.notice_message_id IS NULL AND p.allow_late AND i.allow_late
 AND p.first_team_id=i.team_a AND p.second_team_id=i.team_b AND p.scheduled_at=i.scheduled_at`, now, id.Value).Scan(&q)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err == nil && (!freshMarket(q, now) || q.Bookmaker != r.Bookmaker) {
		return nil, nil
	}
	return q, err
}

func (r *OddsRepository) MarkMarketPreview(ctx context.Context, id common.PollID, message int64) error {
	_, err := executor(ctx, r.pool).Exec(ctx, "UPDATE poll_market_preview SET notice_message_id=$2 WHERE poll_id=$1 AND notice_message_id IS NULL", id.Value, message)
	return err
}

func (r *OddsRepository) QueueMarketPreviews(ctx context.Context, now time.Time) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		rows, err := executor(ctx, r.pool).Query(ctx, marketAudience+`
 UPDATE poll_market_preview p SET quote=s.quote
 FROM interested i JOIN market_odds_search s ON s.match_id=i.id AND s.bookmaker=$2
 WHERE p.poll_id=i.poll_id AND p.first_team_id=i.team_a AND p.second_team_id=i.team_b AND p.scheduled_at=i.scheduled_at AND p.quote IS NULL AND p.allow_late AND i.allow_late AND i.telegram_message_id IS NOT NULL
 AND s.first_team_id=i.team_a AND s.second_team_id=i.team_b AND s.series_kind=i.series_kind AND s.series_size=i.series_size
 AND i.scheduled_at=s.scheduled_at AND s.checked_at>$1::timestamptz-interval '24 hours' AND s.quote IS NOT NULL
 AND (s.quote->>'observedAt')::timestamptz BETWEEN $1::timestamptz - $3 * interval '1 second' AND $1
 AND (s.quote->>'observedAt')::timestamptz<i.scheduled_at AND s.quote->>'bookmaker'=$2
 RETURNING p.poll_id,i.chat_id`, now, r.Bookmaker, prediction.MarketMaxAge.Seconds())
		if err != nil {
			return err
		}
		notices, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (prediction.OddsNotice, error) {
			var id uuid.UUID
			n := prediction.OddsNotice{Market: true}
			err := row.Scan(&id, &n.ChatID)
			n.PollID = id.String()
			return n, err
		})
		if err != nil {
			return err
		}
		for _, n := range notices {
			raw, err := json.Marshal(n)
			if err != nil {
				return err
			}
			if _, err = NewOutbox(r.pool).Enqueue(ctx, "MATCH_POLL", n.PollID, "telegram.poll-odds", string(raw)); err != nil {
				return err
			}
		}
		return nil
	})
}
