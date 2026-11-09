package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type TelegramMedia struct{ pool *pgxpool.Pool }

func NewTelegramMedia(pool *pgxpool.Pool) *TelegramMedia { return &TelegramMedia{pool} }
func (r *TelegramMedia) FindMediaFile(ctx context.Context, key string, bot int64, kind string) (string, error) {
	var id string
	err := executor(ctx, r.pool).QueryRow(ctx, `UPDATE telegram_media_file SET last_used_at=now() WHERE cache_key=$1 AND bot_id=$2 AND kind=$3 RETURNING file_id`, key, bot, kind).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}
func (r *TelegramMedia) SaveMediaFile(ctx context.Context, key string, bot int64, kind, id string) error {
	if id == "" {
		_, err := executor(ctx, r.pool).Exec(ctx, `DELETE FROM telegram_media_file WHERE cache_key=$1 AND bot_id=$2 AND kind=$3`, key, bot, kind)
		return err
	}
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO telegram_media_file(cache_key,bot_id,kind,file_id) VALUES($1,$2,$3,$4) ON CONFLICT(cache_key,bot_id,kind) DO UPDATE SET file_id=excluded.file_id,last_used_at=now()`, key, bot, kind, id)
	return err
}
func (r *TelegramMedia) Delivery(ctx context.Context, key string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT response FROM telegram_delivery_receipt WHERE delivery_key=$1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return raw, err
}
func (r *TelegramMedia) SaveDelivery(ctx context.Context, key string, raw json.RawMessage) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO telegram_delivery_receipt(delivery_key,response) VALUES($1,$2) ON CONFLICT DO NOTHING`, key, raw)
	return err
}
