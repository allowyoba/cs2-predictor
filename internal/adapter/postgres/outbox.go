package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"cs2predictor/internal/platform/common"
)

// Outbox stores messages in outbox_event. Enqueue must share the domain write's
// transaction.
//
// Pending returns due, undelivered rows below OutboxMaxAttempts. Failed delays retries
// by min(300, 2^attempts) seconds using the pre-increment attempt count, and truncates
// last_error to 4000 bytes.
//
// Published and Failed use (id, occurred_at) so PostgreSQL can prune updates to the
// right daily partition.
type Outbox struct {
	pool *pgxpool.Pool
}

func NewOutbox(pool *pgxpool.Pool) *Outbox {
	return &Outbox{pool: pool}
}

func (o *Outbox) Enqueue(ctx context.Context, aggregateType, aggregateID, eventType, payload string) (uuid.UUID, error) {
	id := uuid.New()
	_, err := executor(ctx, o.pool).Exec(ctx,
		`INSERT INTO outbox_event(id, aggregate_type, aggregate_id, event_type, payload, occurred_at)
		 VALUES ($1, $2, $3, $4, $5::jsonb, now())`,
		id, aggregateType, aggregateID, eventType, payload)
	return id, err
}

func (o *Outbox) EnqueueBatch(ctx context.Context, aggregateType, aggregateID, eventType string, payloads []string) error {
	if len(payloads) == 0 {
		return nil
	}
	_, err := executor(ctx, o.pool).Exec(ctx, `INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at)
 SELECT gen_random_uuid(),$1,$2,$3,body::jsonb,now() FROM unnest($4::text[]) AS batch(body)`, aggregateType, aggregateID, eventType, payloads)
	return err
}

const outboxDestination = `COALESCE(
	NULLIF(NULLIF(payload->>'chatId', '0'), ''),
	NULLIF(NULLIF(payload->>'chat_id', '0'), ''),
	NULLIF(NULLIF(payload->>'userId', '0'), ''),
	NULLIF(NULLIF(payload->>'user_id', '0'), ''), '')`

// outboxRecipientReadySQL is shared by dispatch and backlog sampling.
const outboxRecipientReadySQL = `(event_type NOT LIKE 'telegram.%' OR NOT EXISTS (
	SELECT 1 FROM outbox_recipient_hold h WHERE h.destination = ` + outboxDestination + ` AND h.until_at > now()
))`

type pendingOutboxEntry struct {
	message     common.OutboxMessage
	destination string
	priority    time.Time
}

func (o *Outbox) Pending(ctx context.Context, limit int) ([]common.OutboxMessage, error) {
	if limit <= 0 {
		return nil, nil
	}
	if err := o.discardUnavailableDestinations(ctx); err != nil {
		return nil, err
	}
	batch, err := o.pendingEntries(ctx, limit, nil)
	if err != nil {
		return nil, err
	}
	if len(batch) == limit && limit > 1 {
		batch, err = o.rebalancePending(ctx, batch, limit)
		if err != nil {
			return nil, err
		}
	}
	messages := make([]common.OutboxMessage, 0, len(batch))
	for _, entry := range batch {
		messages = append(messages, entry.message)
	}
	return messages, nil
}

const urgentOutboxSQL = `event_type IN ('telegram.poll-reminder','telegram.poll-schedule','telegram.match-result','telegram.event-eve','telegram.admin-alert')`
const pendingOutboxSQL = `published_at IS NULL AND discarded_at IS NULL AND attempts < $1 AND next_attempt_at <= now()`
const pendingColumnsSQL = `id, aggregate_type, aggregate_id, event_type, payload::text, occurred_at, attempts, ` + outboxDestination + ` AS dest`
const readyOutboxSQL = ` FROM outbox_event WHERE ` + pendingOutboxSQL + ` AND ` + outboxRecipientReadySQL
const selectOutboxSQL = `SELECT ` + pendingColumnsSQL + `, CASE WHEN ` + urgentOutboxSQL + ` THEN occurred_at END` + readyOutboxSQL

const priorityLead = 2 * time.Minute

func (o *Outbox) pendingEntries(ctx context.Context, limit int, excluded *string) ([]pendingOutboxEntry, error) {
	query := selectOutboxSQL
	args := []any{common.OutboxMaxAttempts, limit}
	if excluded != nil {
		query += ` AND ` + outboxDestination + ` <> $3`
		args = append(args, *excluded)
	}
	batch, err := o.readPending(ctx, query+` ORDER BY occurred_at,id LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	if len(batch) == limit {
		extra, err := o.priorityCandidates(ctx, limit, excluded, batch[limit-1].message)
		if err != nil {
			return nil, err
		}
		batch = append(batch, extra...)
	}
	prioritizePending(batch)
	return batch[:min(limit, len(batch))], nil
}

// Only scan ahead for urgent recipients when a full FIFO batch would hide them.
// Select their oldest ready message so a later alert cannot overtake its predecessor.
func (o *Outbox) priorityCandidates(ctx context.Context, limit int, excluded *string, after common.OutboxMessage) ([]pendingOutboxEntry, error) {
	const later = ` AND (occurred_at,id)>($3,$4) AND occurred_at<$5`
	const candidates = `WITH urgent_dest AS MATERIALIZED (
  SELECT ` + outboxDestination + ` AS dest, occurred_at FROM outbox_event WHERE ` + pendingOutboxSQL + `
  AND ` + outboxRecipientReadySQL + ` AND ` + urgentOutboxSQL + later + `
  AND ($6::text IS NULL OR ` + outboxDestination + ` <> $6)
  ORDER BY occurred_at,id LIMIT $2
 )
 SELECT first.*, u.urgent_at
 FROM (SELECT dest,min(occurred_at) AS urgent_at FROM urgent_dest GROUP BY dest) u
 CROSS JOIN LATERAL (
 SELECT ` + pendingColumnsSQL + readyOutboxSQL + later + ` AND ` + outboxDestination + `=u.dest
 ORDER BY occurred_at,id LIMIT 1
 ) first ORDER BY first.occurred_at,first.id`
	return o.readPending(ctx, candidates, common.OutboxMaxAttempts, limit, after.OccurredAt, after.ID, after.OccurredAt.Add(priorityLead), excluded)
}

func (o *Outbox) readPending(ctx context.Context, query string, args ...any) ([]pendingOutboxEntry, error) {
	rows, err := executor(ctx, o.pool).Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []pendingOutboxEntry
	for rows.Next() {
		var entry pendingOutboxEntry
		m := &entry.message
		var urgentAt *time.Time
		if err := rows.Scan(&m.ID, &m.AggregateType, &m.AggregateID, &m.Type, &m.Payload, &m.OccurredAt, &m.Attempts, &entry.destination, &urgentAt); err != nil {
			return nil, err
		}
		entry.priority = m.OccurredAt
		if urgentAt != nil && urgentAt.Add(-priorityLead).Before(entry.priority) {
			entry.priority = urgentAt.Add(-priorityLead)
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func prioritizePending(entries []pendingOutboxEntry) {
	// Propagate deadlines backwards only within the same destination.
	earliest := make(map[string]time.Time)
	for i := len(entries) - 1; i >= 0; i-- {
		entry := &entries[i]
		if at, ok := earliest[entry.destination]; ok && at.Before(entry.priority) {
			entry.priority = at
		}
		earliest[entry.destination] = entry.priority
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if !a.priority.Equal(b.priority) {
			return a.priority.Before(b.priority)
		}
		if !a.message.OccurredAt.Equal(b.message.OccurredAt) {
			return a.message.OccurredAt.Before(b.message.OccurredAt)
		}
		return bytes.Compare(a.message.ID[:], b.message.ID[:]) < 0
	})
}

func (o *Outbox) rebalancePending(ctx context.Context, batch []pendingOutboxEntry, limit int) ([]pendingOutboxEntry, error) {
	counts := make(map[string]int)
	for _, entry := range batch {
		counts[entry.destination]++
	}
	for destination, count := range counts {
		if count > limit/2 {
			return o.reserveOtherDestinations(ctx, batch, limit, destination)
		}
	}
	return batch, nil
}

func (o *Outbox) reserveOtherDestinations(ctx context.Context, batch []pendingOutboxEntry, limit int, dominant string) ([]pendingOutboxEntry, error) {
	others, err := o.pendingEntries(ctx, limit/2, &dominant)
	if err != nil || len(others) == 0 {
		return batch, err
	}
	// Keep the oldest entries for the dominant recipient and merge the reserved slots.
	merged := make([]pendingOutboxEntry, 0, limit)
	merged = append(merged, others...)
	for _, entry := range batch {
		if len(merged) == limit {
			break
		}
		if entry.destination == dominant {
			merged = append(merged, entry)
		}
	}
	prioritizePending(merged)
	return merged, nil
}

func (o *Outbox) Published(ctx context.Context, id uuid.UUID, occurredAt time.Time) error {
	_, err := executor(ctx, o.pool).Exec(ctx,
		`UPDATE outbox_event SET published_at = now(), discarded_at = NULL, last_error = NULL,
          payload = CASE WHEN `+surveyInFlight+` THEN payload-'surveyAttempt'-'surveyAttemptAt' ELSE payload END
		 WHERE id = $1 AND occurred_at = $2 AND published_at IS NULL`, id, occurredAt)
	return err
}

func outboxErrorText(message string) string {
	message = strings.ToValidUTF8(strings.ReplaceAll(message, "\x00", "�"), "�")
	const maxBytes = 4000
	if len(message) <= maxBytes {
		return message
	}
	end := maxBytes
	for !utf8.RuneStart(message[end]) {
		end--
	}
	return message[:end]
}

func (o *Outbox) Failed(ctx context.Context, id uuid.UUID, occurredAt time.Time, errText string) error {
	_, err := executor(ctx, o.pool).Exec(ctx,
		`UPDATE outbox_event SET attempts = CASE WHEN `+surveyInFlight+` THEN $4 ELSE attempts + 1 END,
         last_error = CASE WHEN `+surveyInFlight+` THEN 'survey_unconfirmed' ELSE $3 END,
		 next_attempt_at = now() + make_interval(secs => least(300, power(2, attempts)::int))
		 WHERE id = $1 AND occurred_at = $2 AND published_at IS NULL AND discarded_at IS NULL`, id, occurredAt, outboxErrorText(errText), common.OutboxMaxAttempts)
	return err
}

// Defer pushes a message's next attempt out to a given time without
// touching its attempt count — see common.Outbox.Defer for why the two are
// different things.
func (o *Outbox) Defer(ctx context.Context, id uuid.UUID, occurredAt time.Time, until time.Time) error {
	_, err := executor(ctx, o.pool).Exec(ctx,
		`UPDATE outbox_event SET next_attempt_at = $3
		 WHERE id = $1 AND occurred_at = $2 AND published_at IS NULL AND discarded_at IS NULL`,
		id, occurredAt, until)
	return err
}

// DeadLetters and ReplayDeadLetters are the operator's view of the
// messages Pending has given up on: attempts at the ceiling, never
// published, and invisible to every other query here.
func (o *Outbox) DeadLetters(ctx context.Context) ([]common.DeadLetterGroup, error) {
	if err := o.discardUnavailableDestinations(ctx); err != nil {
		return nil, err
	}
	rows, err := executor(ctx, o.pool).Query(ctx,
		`SELECT event_type, count(*), min(occurred_at), max(occurred_at),
		        coalesce((array_agg(last_error ORDER BY occurred_at DESC))[1], ''),
		        count(*) FILTER (WHERE `+surveyInFlight+`)
		   FROM outbox_event
		  WHERE published_at IS NULL AND discarded_at IS NULL AND attempts >= $1
		  GROUP BY event_type
		  ORDER BY count(*) DESC, event_type`, common.OutboxMaxAttempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.DeadLetterGroup
	for rows.Next() {
		var g common.DeadLetterGroup
		if err := rows.Scan(&g.EventType, &g.Count, &g.Oldest, &g.Newest, &g.LastError, &g.Unconfirmed); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Row versions distinguish a second exhaustion of the same messages.
const replayCandidates = `SELECT id,occurred_at,xmin AS version FROM outbox_event
 WHERE published_at IS NULL AND discarded_at IS NULL AND attempts >= $1 AND NOT ` + surveyInFlight + `
 ORDER BY id,occurred_at`
const replayRevision = `left(encode(sha256(convert_to(string_agg(id::text || '/' || occurred_at::text || '/' || version::text, ',' ORDER BY id,occurred_at),'UTF8')),'hex'),32)`

func (o *Outbox) ReplayPreview(ctx context.Context) (int, string, error) {
	if err := o.discardUnavailableDestinations(ctx); err != nil {
		return 0, "", err
	}
	var count int
	var revision string
	err := executor(ctx, o.pool).QueryRow(ctx, `SELECT count(*),coalesce(`+replayRevision+`, '') FROM (`+replayCandidates+`) reviewed`, common.OutboxMaxAttempts).Scan(&count, &revision)
	return count, revision, err
}

func (o *Outbox) ReplayReviewed(ctx context.Context, revision string) (int, error) {
	if err := o.discardUnavailableDestinations(ctx); err != nil {
		return 0, err
	}
	tag, err := executor(ctx, o.pool).Exec(ctx, `WITH reviewed AS MATERIALIZED (`+replayCandidates+` FOR UPDATE)
 UPDATE outbox_event o SET attempts=0,next_attempt_at=now()
 FROM reviewed r WHERE o.id=r.id AND o.occurred_at=r.occurred_at
 AND (SELECT `+replayRevision+` FROM reviewed)=$2`, common.OutboxMaxAttempts, revision)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func (o *Outbox) Discard(ctx context.Context, id uuid.UUID, occurredAt time.Time, reason string) error {
	// Release a cancelled initial question in the same write, never a published one.
	_, err := executor(ctx, o.pool).Exec(ctx, `
		WITH cancelled AS (
		 UPDATE outbox_event SET discarded_at=now(), last_error=$3
		 WHERE id=$1 AND occurred_at=$2 AND published_at IS NULL AND discarded_at IS NULL AND NOT `+surveyInFlight+`
		 RETURNING event_type,aggregate_id,payload->>'setupKey' AS question
		)
		DELETE FROM scheduled_report r USING cancelled c
		WHERE c.event_type='telegram.setup-survey' AND r.report_type='INITIAL_SURVEY'
		AND r.chat_id::text=c.aggregate_id AND r.period_key=c.question
		AND NOT EXISTS (SELECT 1 FROM settings_survey_poll s
		                WHERE s.chat_id=r.chat_id AND s.payload->>'setupKey'=r.period_key)`, id, occurredAt, outboxErrorText(reason))
	return err
}

const pendingTelegramDelivery = `o.published_at IS NULL AND o.discarded_at IS NULL AND o.event_type LIKE 'telegram.%'`

func (o *Outbox) HoldRecipient(ctx context.Context, destination int64, until time.Time) error {
	_, err := executor(ctx, o.pool).Exec(ctx, `
		INSERT INTO outbox_recipient_hold(destination, until_at) VALUES ($1::bigint::text, $2)
		ON CONFLICT (destination) DO UPDATE SET until_at=GREATEST(outbox_recipient_hold.until_at, EXCLUDED.until_at)`,
		destination, until)
	return err
}

const unavailableOutboxRecipients = `
	SELECT id::text AS destination, true AS personal
	FROM telegram_user WHERE id>0 AND dm_unavailable_since IS NOT NULL
	UNION ALL
	SELECT id::text AS destination, false AS personal
	FROM telegram_chat WHERE id<0 AND NOT active
`

const unavailableOutboxDelivery = outboxDestination + `=d.destination
	AND (d.personal OR o.event_type IN (
		'telegram.ai-forecast','telegram.poll-gif','telegram.poll-stream','telegram.poll-pin',
		'telegram.poll-unpin','telegram.poll-schedule','telegram.match-result','telegram.event-finished','telegram.monthly-digest',
		'telegram.annual-digest','telegram.big-event-discovered','telegram.auto-subscribed',
		'telegram.target-cross-sell-offer','telegram.event-eve','telegram.milestone'
	))`

func (o *Outbox) discardUnavailableDestinations(ctx context.Context) error {
	_, err := executor(ctx, o.pool).Exec(ctx, `
		WITH expired_holds AS (
			DELETE FROM outbox_recipient_hold WHERE until_at <= now()
		), unavailable AS (`+unavailableOutboxRecipients+`)
		UPDATE outbox_event o SET discarded_at=now()
		FROM unavailable d WHERE `+pendingTelegramDelivery+` AND `+unavailableOutboxDelivery)
	return err
}

const supersededMatchResult = "superseded match result"

func (o *Outbox) MatchDelivery(ctx context.Context, chatID common.ChatID, matchID common.MatchID) ([]common.MatchDelivery, error) {
	rows, err := executor(ctx, o.pool).Query(ctx, `
		SELECT p.status, p.telegram_message_id IS NOT NULL, m.scheduled_at, p.closes_at,
		       delivery.next_attempt, COALESCE(delivery.last_error, ''), delivery.last_error IS NOT NULL
		FROM match_poll p
		JOIN esport_match m ON m.id=p.match_id
		LEFT JOIN outbox_recipient_hold h ON h.destination=p.chat_id::text AND h.until_at > now()
		LEFT JOIN LATERAL (
		  SELECT last_error,
		         CASE WHEN discarded_at IS NULL AND attempts < $3
		              THEN GREATEST(next_attempt_at, h.until_at) END AS next_attempt
		  FROM outbox_event
		  WHERE aggregate_type='MATCH_POLL' AND aggregate_id=p.id::text
		    AND COALESCE(payload->>'chatId', payload->>'chat_id')=p.chat_id::text
		    AND published_at IS NULL AND COALESCE(payload->>'userId', payload->>'user_id') IS NULL
		    AND (discarded_at IS NULL OR last_error IS DISTINCT FROM $4)
		    AND (last_error IS NOT NULL OR (
		      discarded_at IS NULL AND attempts < $3 AND GREATEST(next_attempt_at, h.until_at) > now()
		    ))
		  ORDER BY occurred_at DESC, id LIMIT 1
		) delivery ON true
		WHERE p.chat_id=$1 AND p.match_id=$2
		ORDER BY p.closes_at DESC, p.id LIMIT 5`, chatID.Value, matchID.Value, common.OutboxMaxAttempts, supersededMatchResult)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.MatchDelivery
	for rows.Next() {
		var poll common.MatchDelivery
		if err := rows.Scan(&poll.Status, &poll.Published, &poll.ScheduledAt, &poll.ClosesAt, &poll.RetryAt, &poll.LastError, &poll.Failed); err != nil {
			return nil, err
		}
		out = append(out, poll)
	}
	return out, rows.Err()
}

func (o *Outbox) ResultDeliveryPending(ctx context.Context, id uuid.UUID, occurredAt time.Time) (bool, error) {
	var pending bool
	err := executor(ctx, o.pool).QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM outbox_event WHERE id=$1 AND occurred_at=$2 AND published_at IS NULL AND discarded_at IS NULL
	)`, id, occurredAt).Scan(&pending)
	return pending, err
}

func (o *Outbox) DiscardPendingMatchResults(ctx context.Context, pollID common.PollID) (*common.MatchResultBaseline, error) {
	var raw []byte
	err := executor(ctx, o.pool).QueryRow(ctx, `
		WITH discarded AS (
			UPDATE outbox_event SET discarded_at=now(), last_error=$2
			WHERE aggregate_type='MATCH_POLL' AND aggregate_id=$1 AND published_at IS NULL AND discarded_at IS NULL
				AND (event_type='telegram.result-recap' OR (
					event_type='telegram.match-result' AND payload ? 'baseline' AND NOT EXISTS (
						SELECT 1 FROM telegram_delivery_receipt r WHERE r.delivery_key=outbox_event.id::text
					)
				))
			RETURNING event_type, payload, occurred_at, id
		)
		SELECT (SELECT payload->'baseline' FROM discarded WHERE event_type='telegram.match-result'
			ORDER BY occurred_at DESC, id DESC LIMIT 1)`, pollID.Value.String(), supersededMatchResult).Scan(&raw)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var baseline *common.MatchResultBaseline
	err = json.Unmarshal(raw, &baseline)
	return baseline, err
}
