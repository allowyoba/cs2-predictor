package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"cs2predictor/internal/platform/common"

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

func (r *TelegramMedia) FindPost(ctx context.Context, post common.PublishedPost) (common.PublishedPost, error) {
	post.MessageID, post.Media = 0, ""
	err := executor(ctx, r.pool).QueryRow(ctx, `
  SELECT message_id, media FROM telegram_published_post WHERE chat_id=$1 AND topic_id=$2 AND post_key=$3`,
		post.ChatID, post.TopicID, post.Key).Scan(&post.MessageID, &post.Media)
	if errors.Is(err, pgx.ErrNoRows) {
		return post, nil
	}
	return post, err
}

// A replay of an older receipt must never replace a newer Telegram reference.
func (r *TelegramMedia) SavePostDelivery(ctx context.Context, key string, post common.PublishedPost) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `
 WITH fresh AS (
  INSERT INTO telegram_delivery_receipt(delivery_key,response) VALUES($1,'{}')
  ON CONFLICT DO NOTHING RETURNING delivery_key
 )
 INSERT INTO telegram_published_post(chat_id,topic_id,post_key,message_id,media)
 SELECT $2::bigint,$3::bigint,$4::text,$5::bigint,$6::text FROM fresh
 WHERE $5::bigint > 0 AND $4::text <> ''
 ON CONFLICT (chat_id,topic_id,post_key) DO UPDATE SET
  message_id=excluded.message_id,media=excluded.media,updated_at=now()`,
		key, post.ChatID, post.TopicID, post.Key, post.MessageID, post.Media)
	return err
}
