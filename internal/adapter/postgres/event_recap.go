package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/platform/common"
)

func (o *Outbox) SaveEventRecap(ctx context.Context, event common.EventID, chat common.ChatID, payload []byte) error {
	if payload == nil {
		// JSON null prevents replay from falling back to an obsolete published recap.
		payload = []byte("null")
	}
	_, err := executor(ctx, o.pool).Exec(ctx,
		"UPDATE event_chat_completion SET recap=$3::jsonb WHERE event_id=$1 AND chat_id=$2",
		event.Value, chat.Value, string(payload))
	return err
}

func (o *Outbox) EventRecap(ctx context.Context, event common.EventID, chat common.ChatID) ([]byte, error) {
	var result []byte
	err := executor(ctx, o.pool).QueryRow(ctx,
		"SELECT COALESCE(recap,(SELECT payload FROM outbox_event WHERE aggregate_type='EVENT' AND aggregate_id=$1::uuid::text AND event_type='telegram.event-finished' AND payload->>'chatId'=$2::bigint::text AND published_at IS NOT NULL ORDER BY occurred_at DESC, id DESC LIMIT 1)) FROM event_chat_completion WHERE event_id=$1 AND chat_id=$2",
		event.Value, chat.Value).Scan(&result)
	if err != nil || len(result) == 0 || string(result) == "null" {
		return nil, err
	}
	var recap common.EventFinishedNotification
	if err := json.Unmarshal(result, &recap); err != nil {
		return nil, err
	}
	if recap.MedalsVerified {
		return result, nil
	}
	return o.addStoredMedals(ctx, event, chat, recap)
}

func (o *Outbox) addStoredMedals(ctx context.Context, event common.EventID, chat common.ChatID, recap common.EventFinishedNotification) ([]byte, error) {
	rows, err := executor(ctx, o.pool).Query(ctx, "SELECT user_id,place FROM event_medal WHERE event_id=$1 AND chat_id=$2", event.Value, chat.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	medals := make(map[int64]string)
	for rows.Next() {
		var user int64
		var place int
		if err := rows.Scan(&user, &place); err != nil {
			return nil, err
		}
		medals[user] = common.EventMedalSymbol(place)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range recap.Standings {
		recap.Standings[i].Medal = medals[recap.Standings[i].UserID]
	}
	recap.MedalsVerified = true
	return json.Marshal(recap)
}

func (o *Outbox) EnqueueEventRecapReplay(ctx context.Context, event common.EventID, chat common.ChatID, operation string, payload []byte) error {
	return RunInTx(ctx, o.pool, func(ctx context.Context) error {
		tag, err := executor(ctx, o.pool).Exec(ctx,
			"INSERT INTO event_recap_replay(event_id,chat_id,operation) VALUES($1,$2,$3) ON CONFLICT DO NOTHING",
			event.Value, chat.Value, operation)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		_, err = o.Enqueue(ctx, "EVENT_REPLAY", event.Value.String(), "telegram.event-finished", string(payload))
		return err
	})
}

func (o *Outbox) DiscardPendingEventRecaps(ctx context.Context, event common.EventID, chat common.ChatID) error {
	_, err := executor(ctx, o.pool).Exec(ctx, `
		UPDATE outbox_event SET discarded_at=now(), last_error='superseded tournament recap'
		WHERE published_at IS NULL AND discarded_at IS NULL AND (
			(aggregate_type='EVENT' AND aggregate_id=$1 AND event_type='telegram.event-finished' AND payload->>'chatId'=$2)
			OR (aggregate_type='EVENT_CHAT' AND aggregate_id=$3 AND event_type='telegram.event-recap-personal')
		)`, event.Value.String(), chat.String(), event.Value.String()+":"+chat.String())
	return err
}

// EventRecapAwaitingSettlement checks the source chat, including for personal recaps.
func (o *Outbox) EventRecapAwaitingSettlement(ctx context.Context, id uuid.UUID, occurredAt time.Time) (bool, error) {
	ex := executor(ctx, o.pool)
	var aggregateID, sourceChat string
	err := ex.QueryRow(ctx, `
		SELECT aggregate_id, COALESCE(payload->>'chatId',payload->>'chat_id','')
		FROM outbox_event WHERE id=$1 AND occurred_at=$2
	`, id, occurredAt).Scan(&aggregateID, &sourceChat)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if event, chat, personal := strings.Cut(aggregateID, ":"); personal {
		aggregateID, sourceChat = event, chat
	}
	event, eventErr := uuid.Parse(aggregateID)
	chat, chatErr := strconv.ParseInt(sourceChat, 10, 64)
	if eventErr != nil || chatErr != nil {
		return false, nil
	}
	ready, err := eventSettlementsReady(ctx, ex, common.ChatID{Value: chat}, common.EventID{Value: event})
	return !ready, err
}
