package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"cybersport-predictor/internal/platform/common"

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
	post.MessageID, post.Media, post.Bucket, post.Line, post.Replaces = 0, "", "", nil, 0
	err := executor(ctx, r.pool).QueryRow(ctx, `
  SELECT message_id, media,result_bucket,result_line FROM telegram_published_post WHERE chat_id=$1 AND topic_id=$2 AND post_key=$3`,
		post.ChatID, post.TopicID, post.Key).Scan(&post.MessageID, &post.Media, &post.Bucket, &post.Line)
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
 ), rebound AS (
  UPDATE telegram_published_post SET message_id=$5, media=$6, updated_at=now()
  WHERE $9::bigint>0 AND $5::bigint>0 AND $9<>$5 AND result_bucket<>'' AND result_bucket=$7
    AND chat_id=$2 AND topic_id=$3 AND message_id=$9 AND post_key<>$4 AND EXISTS(SELECT 1 FROM fresh)
 )
 INSERT INTO telegram_published_post(chat_id,topic_id,post_key,message_id,media,result_bucket,result_line)
 SELECT $2::bigint,$3::bigint,$4::text,$5::bigint,$6::text,$7::text,NULLIF($8::jsonb,'null'::jsonb) FROM fresh
 WHERE $5::bigint > 0 AND $4::text <> ''
 ON CONFLICT (chat_id,topic_id,post_key) DO UPDATE SET
  message_id=excluded.message_id,media=excluded.media,updated_at=now(),
  result_bucket=excluded.result_bucket,result_line=excluded.result_line`,
		key, post.ChatID, post.TopicID, post.Key, post.MessageID, post.Media, post.Bucket, post.Line, post.Replaces)
	return err
}

// Corrections keep their original group even after a style or timezone change.
func (r *TelegramMedia) ResultGroup(ctx context.Context, post common.PublishedPost) ([]common.PublishedPost, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
 SELECT post_key,message_id,media,result_line FROM telegram_published_post
 WHERE chat_id=$1 AND topic_id=$2 AND result_bucket<>'' AND result_bucket=$3
 AND message_id=COALESCE(NULLIF($4::bigint,0),(
 SELECT message_id FROM telegram_published_post
 WHERE chat_id=$1 AND topic_id=$2 AND result_bucket<>'' AND result_bucket=$3
 ORDER BY message_id DESC LIMIT 1))`, post.ChatID, post.TopicID, post.Bucket, post.MessageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var group []common.PublishedPost
	for rows.Next() {
		item := common.PublishedPost{ChatID: post.ChatID, TopicID: post.TopicID, Bucket: post.Bucket}
		if err := rows.Scan(&item.Key, &item.MessageID, &item.Media, &item.Line); err != nil {
			return nil, err
		}
		if item.Line == nil {
			return nil, errors.New("missing grouped score")
		}
		group = append(group, item)
	}
	return group, rows.Err()
}
