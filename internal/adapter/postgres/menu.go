package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func menuTable(id common.ChatID) string {
	if id.Value > 0 {
		return "private_menu_message"
	}
	return "chat_menu_message"
}

func (r *ChatRepository) TrackMenu(ctx context.Context, message chat.MenuMessage) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO `+menuTable(message.ChatID)+`(chat_id,message_id,locale,last_activity,created_at) VALUES ($1,$2,$3,$4,$4)
 ON CONFLICT (chat_id,message_id) DO UPDATE SET last_activity = excluded.last_activity, locale = excluded.locale`, message.ChatID.Value, message.MessageID, message.Locale, message.LastActivity)
	return err
}
func (r *ChatRepository) TouchMenu(ctx context.Context, chatID common.ChatID, messageID int64, now time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE `+menuTable(chatID)+` SET last_activity = $3 WHERE chat_id = $1 AND message_id = $2`, chatID.Value, messageID, now)
	return err
}
func (r *ChatRepository) StaleMenus(ctx context.Context, before, now time.Time, limit int) ([]chat.MenuMessage, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT chat_id,message_id,locale,last_activity,created_at FROM (
		SELECT chat_id,message_id,locale,last_activity,created_at FROM chat_menu_message WHERE created_at < $1 AND (cleanup_retry_at IS NULL OR cleanup_retry_at <= $2)
		UNION ALL
		SELECT chat_id,message_id,locale,last_activity,created_at FROM private_menu_message WHERE created_at < $1 AND (cleanup_retry_at IS NULL OR cleanup_retry_at <= $2)
	) menus ORDER BY created_at, chat_id, message_id LIMIT $3`, before, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var messages []chat.MenuMessage
	for rows.Next() {
		var m chat.MenuMessage
		if err := rows.Scan(&m.ChatID.Value, &m.MessageID, &m.Locale, &m.LastActivity, &m.CreatedAt); err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
}
func (r *ChatRepository) DeferMenuCleanup(ctx context.Context, message chat.MenuMessage, until time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE `+menuTable(message.ChatID)+`
		SET cleanup_retry_at = GREATEST(cleanup_retry_at, $3) WHERE chat_id = $1 AND message_id = $2`,
		message.ChatID.Value, message.MessageID, until)
	return err
}

func (r *ChatRepository) ForgetMenu(ctx context.Context, message chat.MenuMessage) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `DELETE FROM `+menuTable(message.ChatID)+` WHERE chat_id = $1 AND message_id = $2 AND last_activity = $3`, message.ChatID.Value, message.MessageID, message.LastActivity)
	return err
}
