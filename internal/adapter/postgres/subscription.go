package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// SubscriptionRepository implements subscription.Repository against
// event_subscription. Unsubscribe soft-deletes (active=false on the
// existing row) rather than deleting it, preserving subscription history.
type SubscriptionRepository struct {
	pool *pgxpool.Pool
}

func NewSubscriptionRepository(pool *pgxpool.Pool) *SubscriptionRepository {
	return &SubscriptionRepository{pool: pool}
}

// Subscribe is a full upsert — re-subscribing overwrites subscribed_at too.
func (r *SubscriptionRepository) Subscribe(ctx context.Context, s subscription.EventSubscription) (subscription.EventSubscription, error) {
	if s.Origin == "" {
		s.Origin = "MANUAL"
	}
	_, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO event_subscription(chat_id, event_id, subscribed_at, active,origin) VALUES ($1, $2, $3, true,COALESCE(NULLIF($4,''),'MANUAL'))
		 ON CONFLICT (chat_id, event_id) DO UPDATE SET subscribed_at = excluded.subscribed_at, active = true,origin=excluded.origin,poll_match_ids=NULL,poll_until=NULL`,
		s.ChatID.Value, s.EventID.Value, s.SubscribedAt, s.Origin)
	s.Active = true
	return s, err
}

// Unsubscribe is a no-op if the row doesn't exist — no error, nothing to
// soft-delete.
func (r *SubscriptionRepository) Unsubscribe(ctx context.Context, chatID common.ChatID, eventID common.EventID) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE event_subscription SET active = false WHERE chat_id = $1 AND event_id = $2`, chatID.Value, eventID.Value)
	return err
}

// The offer reconciler can renew a subscription without taking the chat settings lock.
func (r *SubscriptionRepository) UnsubscribeIfCurrent(ctx context.Context, chatID common.ChatID, eventID common.EventID, requestedAt time.Time) (bool, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		UPDATE event_subscription s SET active=false
		FROM tournament_event e
		WHERE s.chat_id=$1 AND s.event_id=$2 AND s.active AND s.subscribed_at <= $3
		  AND e.id=s.event_id AND `+subscribableEvent, chatID.Value, eventID.Value, requestedAt)
	return tag.RowsAffected() == 1, err
}

func (r *SubscriptionRepository) SubscribedChats(ctx context.Context, eventID common.EventID) ([]common.ChatID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT chat_id FROM event_subscription WHERE event_id = $1 AND active = true`, eventID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.ChatID
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, common.ChatID{Value: id})
	}
	return out, rows.Err()
}

// ActiveEventIDs deliberately does NOT filter by event status: a match sync
// still needs to run for an event that has just flipped to FINISHED, so its
// last match's terminal status/score gets persisted (settlement and
// EventCompletionService depend on it) before the event stops being fetched
// via subscription.Repository.Subscriptions, which does apply that filter.
func (r *SubscriptionRepository) ActiveEventIDs(ctx context.Context) ([]common.EventID, error) {
	return r.eventIDs(ctx, activeEventIDs)
}

const activeEventIDs = "SELECT DISTINCT event_id FROM event_subscription WHERE active"

// Keep outstanding results in the normal batch without re-enabling publications or roster sync.
func (r *SubscriptionRepository) MatchSyncEventIDs(ctx context.Context) ([]common.EventID, error) {
	return r.eventIDs(ctx, activeEventIDs+` UNION
 SELECT m.event_id FROM match_poll p
 JOIN telegram_chat c ON c.id=p.chat_id AND c.active
 JOIN esport_match m ON m.id=p.match_id
 WHERE p.status IN ('OPEN','CLOSED') AND p.telegram_message_id>0
 AND p.closes_at>=now()-interval '7 days'
 AND (m.status IN ('NOT_STARTED','RUNNING','POSTPONED') OR (`+missingFinalScore+`))
 AND NOT EXISTS (SELECT FROM match_settlement ms WHERE ms.poll_id=p.id)`)
}

func (r *SubscriptionRepository) eventIDs(ctx context.Context, query string) ([]common.EventID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.EventID
	for rows.Next() {
		var id [16]byte
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, common.EventID{Value: id})
	}
	return out, rows.Err()
}

const subscribableEvent = `e.status IN ('UPCOMING','RUNNING') AND (e.ends_at IS NULL OR e.ends_at>now())`

func (r *SubscriptionRepository) Subscriptions(ctx context.Context, chatID common.ChatID) ([]subscription.EventSubscription, error) {
	return r.subscriptions(ctx, chatID, subscribableEvent)
}

// Keep archives out of the active feed and include only events safe to stop polling.
func (r *SubscriptionRepository) ManagedSubscriptions(ctx context.Context, chatID common.ChatID) ([]subscription.EventSubscription, error) {
	return r.subscriptions(ctx, chatID, "("+subscribableEvent+") OR ("+archivableEvent+")")
}

func (r *SubscriptionRepository) subscriptions(ctx context.Context, chatID common.ChatID, filter string) ([]subscription.EventSubscription, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT s.chat_id, s.event_id, s.subscribed_at, s.active,s.origin
		   FROM event_subscription s
		   JOIN tournament_event e ON e.id = s.event_id
		  WHERE s.chat_id = $1
		    AND s.active = true
		    AND (`+filter+`)
		  ORDER BY e.starts_at ASC NULLS LAST, e.name ASC,e.id`, chatID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []subscription.EventSubscription
	for rows.Next() {
		var s subscription.EventSubscription
		var chatVal int64
		var eventVal [16]byte
		if err := rows.Scan(&chatVal, &eventVal, &s.SubscribedAt, &s.Active, &s.Origin); err != nil {
			return nil, err
		}
		s.ChatID = common.ChatID{Value: chatVal}
		s.EventID = common.EventID{Value: eventVal}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Provider status alone can precede the final match, a recount or tournament awards.
const archivableEvent = `e.status IN ('FINISHED','CANCELLED')
 AND NOT e.match_snapshot_incomplete
 AND (EXISTS (SELECT 1 FROM event_chat_completion c WHERE c.chat_id=s.chat_id AND c.event_id=e.id)
      OR (e.status='CANCELLED' AND NOT EXISTS (SELECT 1 FROM esport_match m WHERE m.event_id=e.id)))
 AND NOT EXISTS (
   SELECT 1 FROM esport_match m
   LEFT JOIN pending_match_settlement b ON b.match_id=m.id
   LEFT JOIN match_poll p ON p.match_id=m.id AND p.chat_id=s.chat_id
   LEFT JOIN match_settlement a ON a.poll_id=p.id
   WHERE m.event_id=e.id AND (
     m.status NOT IN ('FINISHED','CANCELLED','FORFEIT') OR b.match_id IS NOT NULL OR p.status='OPEN'
     OR a.needs_vote_recount
     OR EXISTS (SELECT 1 FROM early_telegram_vote v WHERE v.telegram_poll_id=p.telegram_poll_id)
     OR (m.status='FINISHED' AND p.status='CLOSED' AND a.poll_id IS NULL
         AND EXISTS (SELECT 1 FROM prediction_vote v WHERE v.poll_id=p.id))
   )
 )`

func (r *SubscriptionRepository) ArchiveFinished(ctx context.Context, chatID common.ChatID, candidates []subscription.EventSubscription) ([]common.EventID, error) {
	ids := make([]uuid.UUID, 0, len(candidates))
	since := make([]time.Time, 0, len(candidates))
	for _, item := range candidates {
		if item.ChatID == chatID {
			ids = append(ids, item.EventID.Value)
			since = append(since, item.SubscribedAt)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH eligible AS (
		  SELECT s.event_id,s.subscribed_at
		    FROM unnest($2::uuid[],$3::timestamptz[]) candidate(id,since)
		    JOIN event_subscription s ON s.chat_id=$1 AND s.event_id=candidate.id AND s.subscribed_at=candidate.since
		    JOIN tournament_event e ON e.id=s.event_id
		   WHERE s.active AND `+archivableEvent+`
		   ORDER BY s.event_id FOR SHARE OF e
		)
		UPDATE event_subscription s SET active=false
		FROM eligible i
		WHERE s.chat_id=$1 AND s.active AND s.event_id=i.event_id AND s.subscribed_at=i.subscribed_at
		RETURNING s.event_id`, chatID.Value, ids, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.EventID
	for rows.Next() {
		var event common.EventID
		if err := rows.Scan(&event.Value); err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, rows.Err()
}
