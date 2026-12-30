package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// TargetSubscriptionRepository implements subscription.TargetRepository
// against target_subscription, mirroring SubscriptionRepository's shape
// (upsert-on-subscribe, soft-delete-on-unsubscribe).
type TargetSubscriptionRepository struct {
	pool *pgxpool.Pool
}

func NewTargetSubscriptionRepository(pool *pgxpool.Pool) *TargetSubscriptionRepository {
	return &TargetSubscriptionRepository{pool: pool}
}

const targetSelect = `SELECT s.chat_id, CASE WHEN s.team_id IS NOT NULL THEN 'TEAM' ELSE 'PLAYER' END,
 COALESCE(s.team_id,s.player_id)::text, COALESCE(t.name,p.nickname,''), s.subscribed_at,s.active,s.mode
 FROM target_subscription s LEFT JOIN team t ON t.id=s.team_id LEFT JOIN player p ON p.id=s.player_id`

func targetColumn(kind subscription.TargetKind) (string, error) {
	switch kind {
	case subscription.TargetTeam:
		return "team_id", nil
	case subscription.TargetPlayer:
		return "player_id", nil
	default:
		return "", fmt.Errorf("invalid subscription target kind: %s", kind)
	}
}
func (r *TargetSubscriptionRepository) SubscribeTarget(ctx context.Context, s subscription.TargetSubscription) (subscription.TargetSubscription, error) {
	column, err := targetColumn(s.Kind)
	if err != nil {
		return s, err
	}
	err = executor(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO target_subscription(chat_id,`+column+`,subscribed_at,active,mode)
		VALUES ($1,$2,$3,true,COALESCE(NULLIF($4,''),'OFFER_AND_MATCHES'))
		ON CONFLICT (chat_id,`+column+`) DO UPDATE
		SET subscribed_at=CASE WHEN target_subscription.active THEN target_subscription.subscribed_at ELSE excluded.subscribed_at END,
		    active=true, mode=COALESCE(NULLIF($4,''),target_subscription.mode)
		RETURNING subscribed_at, mode`, s.ChatID.Value, s.TargetID, s.SubscribedAt, s.Mode).Scan(&s.SubscribedAt, &s.Mode)
	s.Active = err == nil
	return s, err
}

func (r *TargetSubscriptionRepository) SetTargetMode(ctx context.Context, chatID common.ChatID, kind subscription.TargetKind, targetID string, mode subscription.FollowMode) (*subscription.TargetSubscription, error) {
	if mode != subscription.MatchesOnly && mode != subscription.OfferAndMatches {
		return nil, fmt.Errorf("invalid follow mode")
	}
	column, err := targetColumn(kind)
	if err != nil {
		return nil, err
	}
	sub := subscription.TargetSubscription{ChatID: chatID, Kind: kind, TargetID: targetID, Active: true}
	err = executor(ctx, r.pool).QueryRow(ctx, `
		WITH changed AS (
		 UPDATE target_subscription SET mode=$3
		 WHERE chat_id=$1 AND `+column+`=$2 AND active AND mode IS DISTINCT FROM $3
		 RETURNING team_id,player_id,mode,subscribed_at)
		SELECT x.mode,x.subscribed_at,COALESCE(t.name,p.nickname,'')
		FROM changed x LEFT JOIN team t ON t.id=x.team_id LEFT JOIN player p ON p.id=x.player_id`,
		chatID.Value, targetID, mode).Scan(&sub.Mode, &sub.SubscribedAt, &sub.TargetName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sub, nil
}

func (r *TargetSubscriptionRepository) UnsubscribeTarget(ctx context.Context, id common.ChatID, kind subscription.TargetKind, targetID string) error {
	column, err := targetColumn(kind)
	if err != nil {
		return err
	}
	_, err = executor(ctx, r.pool).Exec(ctx, `UPDATE target_subscription SET active=false WHERE chat_id=$1 AND `+column+`=$2`, id.Value, targetID)
	return err
}
func (r *TargetSubscriptionRepository) TargetSubscriptions(ctx context.Context, id common.ChatID) ([]subscription.TargetSubscription, error) {
	return r.targets(ctx, targetSelect+` WHERE s.chat_id=$1 AND s.active ORDER BY COALESCE(t.name,p.nickname),s.id`, id.Value)
}
func (r *TargetSubscriptionRepository) SubscribersOf(ctx context.Context, kind subscription.TargetKind, targetID string) ([]subscription.TargetSubscription, error) {
	column, err := targetColumn(kind)
	if err != nil {
		return nil, err
	}
	return r.targets(ctx, targetSelect+` WHERE s.`+column+`=$1 AND s.active`, targetID)
}
func (r *TargetSubscriptionRepository) targets(ctx context.Context, query string, args ...any) ([]subscription.TargetSubscription, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []subscription.TargetSubscription
	for rows.Next() {
		var s subscription.TargetSubscription
		if err := rows.Scan(&s.ChatID.Value, &s.Kind, &s.TargetID, &s.TargetName, &s.SubscribedAt, &s.Active, &s.Mode); err != nil {
			return nil, err
		}
		result = append(result, s)
	}
	return result, rows.Err()
}

// TargetCrossSellRepository implements subscription.CrossSellRepository
// against target_cross_sell_offer.
type TargetCrossSellRepository struct {
	pool *pgxpool.Pool
}

func NewTargetCrossSellRepository(pool *pgxpool.Pool) *TargetCrossSellRepository {
	return &TargetCrossSellRepository{pool: pool}
}

// RecordOffer relies on the primary key (chat_id, event_id) to dedupe: a
// second offer for the same tournament, from any target subscription, is
// silently absorbed rather than erroring, and isNew reports which happened.
func (r *TargetCrossSellRepository) RecordOffer(ctx context.Context, o subscription.CrossSellOffer) (bool, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO target_cross_sell_offer(chat_id, event_id, kind, target_id, offered_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (chat_id, event_id) DO NOTHING`,
		o.ChatID.Value, o.EventID.Value, string(o.Kind), o.TargetID, o.OfferedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (r *TargetCrossSellRepository) MarkDismissed(ctx context.Context, chatID common.ChatID, eventID common.EventID) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE target_cross_sell_offer SET dismissed = true WHERE chat_id = $1 AND event_id = $2`,
		chatID.Value, eventID.Value)
	return err
}

func (r *TargetCrossSellRepository) MarkSubscribed(ctx context.Context, chatID common.ChatID, eventID common.EventID) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`UPDATE target_cross_sell_offer SET subscribed = true WHERE chat_id = $1 AND event_id = $2`,
		chatID.Value, eventID.Value)
	return err
}
