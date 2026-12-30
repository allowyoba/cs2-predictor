package postgres

import (
	"context"

	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
)

const archivedWithoutResult = `
 SELECT p.id AS poll_id,p.match_id FROM match_poll p JOIN esport_match m ON p.match_id=m.id
 JOIN tournament_event e ON e.id=m.event_id
 WHERE p.status='CLOSED' AND p.telegram_message_id IS NOT NULL AND e.status='FINISHED'
   AND m.status IN ('NOT_STARTED','RUNNING') AND p.closes_at < now()-interval '1 hour'`

// An expired retry budget is not proof of failure. Only a receipt authorizes a local ACK.
const resultDeliveryState = `
 SELECT p.id AS poll_id, CASE
  WHEN d.delivery_key IS NOT NULL THEN 'confirmed'
  WHEN o.published_at IS NOT NULL OR o.attempts>=$1 THEN 'uncertain'
  WHEN h.until_at>now() THEN 'held'
  WHEN o.next_attempt_at<=now() THEN 'ready'
  WHEN o.attempts>0 THEN 'retry'
  ELSE 'deferred' END AS state
 FROM outbox_event o
 JOIN match_poll p ON p.id::text=o.aggregate_id AND p.chat_id::text=o.payload->>'chatId'
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 LEFT JOIN telegram_delivery_receipt d ON d.delivery_key=o.id::text
 LEFT JOIN outbox_recipient_hold h ON h.destination=p.chat_id::text
 WHERE o.event_type='telegram.match-result' AND o.aggregate_type='MATCH_POLL'
 AND o.discarded_at IS NULL AND p.status='CLOSED' AND p.telegram_message_id IS NOT NULL
 AND (o.published_at IS NULL OR (o.published_at>=now()-interval '24 hours' AND d.delivery_key IS NULL))`

func (o *Outbox) DeliveryIssues(ctx context.Context, group common.ChatID, offset, limit int) ([]common.DeliveryIssue, error) {
	if group.Value >= 0 || limit < 1 || offset < 0 {
		return nil, nil
	}
	rows, err := executor(ctx, o.pool).Query(ctx, `
 WITH gaps AS (
 SELECT poll_id,'review' AS reason FROM (`+unsettledPublishedPolls+`) s WHERE NOT s.teams_match OR NOT s.scored
 UNION ALL SELECT poll_id,'archive' FROM (`+archivedWithoutResult+`) a
 UNION ALL SELECT DISTINCT poll_id,'uncertain' FROM (`+resultDeliveryState+`) r WHERE state='uncertain'
 )
 SELECT p.closes_at,COALESCE(a.name,'—'),COALESCE(b.name,'—'),g.reason,p.telegram_message_id,p.topic_id
 FROM gaps g JOIN match_poll p ON p.id=g.poll_id
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 LEFT JOIN match_team mt1 ON mt1.match_id=p.match_id AND mt1.position=1
 LEFT JOIN match_team mt2 ON mt2.match_id=p.match_id AND mt2.position=2
 LEFT JOIN team a ON a.id=mt1.team_id LEFT JOIN team b ON b.id=mt2.team_id
 WHERE p.chat_id=$2
 ORDER BY (g.reason='archive'),p.closes_at DESC,p.id,g.reason LIMIT $3 OFFSET $4`, common.OutboxMaxAttempts, group.Value, min(limit, 11), offset)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (common.DeliveryIssue, error) {
		var issue common.DeliveryIssue
		var message, topic *int64
		err := row.Scan(&issue.At, &issue.First, &issue.Second, &issue.Reason, &message, &topic)
		issue.Link = common.TelegramMessageURL(group.Value, message, topic)
		return issue, err
	})
}

// Queueing the unpin and finishing the original event must succeed together.
func (o *Outbox) AcknowledgeResults(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	var count int
	err := RunInTx(ctx, o.pool, func(ctx context.Context) error {
		rows, err := executor(ctx, o.pool).Query(ctx, `
 WITH confirmed AS (
 SELECT o.id,o.occurred_at,p.id AS poll_id,p.chat_id,p.telegram_message_id
 FROM outbox_event o JOIN telegram_delivery_receipt d ON d.delivery_key=o.id::text
 JOIN match_poll p ON p.id::text=o.aggregate_id AND p.chat_id::text=o.payload->>'chatId'
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 WHERE o.event_type='telegram.match-result' AND o.aggregate_type='MATCH_POLL'
 AND o.published_at IS NULL AND o.discarded_at IS NULL AND p.status='CLOSED'
 AND p.telegram_message_id::text=o.payload->>'replyToMessageId'
 AND d.created_at>=o.occurred_at AND d.created_at<now()-interval '1 minute'
 ORDER BY o.occurred_at,o.id LIMIT $1 FOR UPDATE OF o SKIP LOCKED
 )
 UPDATE outbox_event o SET published_at=now(),last_error=NULL FROM confirmed f
 WHERE o.id=f.id AND o.occurred_at=f.occurred_at AND o.published_at IS NULL AND o.discarded_at IS NULL
 RETURNING f.poll_id,f.chat_id,f.telegram_message_id`, limit)
		if err != nil {
			return err
		}
		polls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (prediction.Poll, error) {
			var p prediction.Poll
			err := row.Scan(&p.ID.Value, &p.ChatID.Value, &p.TelegramMessageID)
			return p, err
		})
		if err != nil {
			return err
		}
		queue := NewPollMessageRepository(o.pool)
		for _, p := range polls {
			if err := queue.enqueue(ctx, p, common.PollMessageUnpin, "telegram.poll-unpin", "true"); err != nil {
				return err
			}
		}
		count = len(polls)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
