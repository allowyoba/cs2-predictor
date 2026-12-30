package postgres

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

// One pending edit per poll. Replayed events always read the latest schedule.
const enqueueScheduleChanges = `
	INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at)
	SELECT gen_random_uuid(),'MATCH_POLL',p.id::text,$3,
		jsonb_build_object('chatId',p.chat_id,'pollId',p.id),now()
	FROM changed d JOIN match_poll p ON p.id=d.poll_id`

func (r *PollMessageRepository) QueuePollSchedules(ctx context.Context, match common.MatchID, at time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `WITH changed AS (
		INSERT INTO poll_message_delivery AS d(poll_id,kind,queued_at)
		SELECT p.id,$2,clock_timestamp() FROM match_poll p JOIN telegram_chat c ON c.id=p.chat_id
		WHERE p.match_id=$1 AND c.active AND p.chat_id<0 AND p.status='OPEN' AND p.bot_managed_deadline
			AND p.closes_at>$4 AND p.telegram_poll_id IS NOT NULL AND p.telegram_message_id>0
		ON CONFLICT (poll_id,kind) DO UPDATE SET message_id=NULL,
			queued_at=GREATEST(excluded.queued_at,d.queued_at + interval '1 microsecond')
		RETURNING poll_id
	)`+enqueueScheduleChanges, match.Value, common.PollMessageSchedule, common.PollScheduleEvent, at)
	return err
}

func (r *PollMessageRepository) clearPollSchedule(ctx context.Context, p prediction.Poll) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `WITH changed AS (
		UPDATE poll_message_delivery SET message_id=NULL,
			queued_at=GREATEST(clock_timestamp(),queued_at + interval '1 microsecond')
		WHERE poll_id=$1 AND kind=$2 RETURNING poll_id
	)`+enqueueScheduleChanges, p.ID.Value, common.PollMessageSchedule, common.PollScheduleEvent)
	return err
}

func (r *PollMessageRepository) pollSchedule(ctx context.Context, id common.PollID, at time.Time) (*common.PollMessage, error) {
	m := common.PollMessage{PollID: id}
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT p.chat_id,p.telegram_message_id,p.topic_id,p.telegram_poll_id,
		c.locale,c.timezone,d.queued_at,d.message_id,em.status,
		p.status<>'OPEN' OR p.closes_at<=$3 OR em.status NOT IN ('NOT_STARTED','POSTPONED')
			OR COALESCE(em.actual_started_at<=$3,false),
		CASE WHEN em.scheduled_at=p.closes_at AND `+matchingPollSides+` THEN p.closes_at END
		FROM poll_message_delivery d JOIN match_poll p ON p.id=d.poll_id
		JOIN telegram_chat c ON c.id=p.chat_id JOIN esport_match em ON em.id=p.match_id
		LEFT JOIN match_team mt1 ON mt1.match_id=em.id AND mt1.position=1
		LEFT JOIN match_team mt2 ON mt2.match_id=em.id AND mt2.position=2
		WHERE p.id=$1 AND d.kind=$2 AND p.bot_managed_deadline AND c.active
			AND p.telegram_poll_id IS NOT NULL AND p.telegram_message_id>0`, id.Value, common.PollMessageSchedule, at).
		Scan(&m.ChatID.Value, &m.ReplyID, &m.TopicID, &m.TelegramPollID, &m.Locale, &m.Timezone,
			&m.QueuedAt, &m.MessageID, &m.MatchStatus, &m.VotingClosed, &m.ScheduledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}
