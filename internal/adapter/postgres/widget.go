package postgres

import (
	"context"
	"cybersport-predictor/internal/platform/widget"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type WidgetRepository struct{ pool *pgxpool.Pool }

func NewWidgetRepository(pool *pgxpool.Pool) *WidgetRepository { return &WidgetRepository{pool: pool} }
func (r *WidgetRepository) Save(ctx context.Context, s widget.Session) error {
	data, err := json.Marshal(s.View)
	if err != nil {
		return err
	}
	_, err = executor(ctx, r.pool).Exec(ctx, `DELETE FROM message_widget WHERE id IN (SELECT id FROM message_widget WHERE expires_at<now() ORDER BY expires_at LIMIT 100)`)
	if err != nil {
		return err
	}
	_, err = executor(ctx, r.pool).Exec(ctx, `INSERT INTO message_widget(id,source_chat_id,target_chat_id,owner_id,expires_at,view) VALUES($1,$2,$3,$4,$5,$6)`, s.ID, s.SourceChatID, s.TargetChatID, s.OwnerID, s.ExpiresAt, data)
	return err
}
func (r *WidgetRepository) Sent(ctx context.Context, id string, messageID int64) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE message_widget SET message_id=$2 WHERE id=$1`, id, messageID)
	return err
}
func (r *WidgetRepository) Find(ctx context.Context, id string) (*widget.Session, error) {
	var s widget.Session
	var data []byte
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT id,source_chat_id,target_chat_id,owner_id,message_id,expires_at,view FROM message_widget WHERE id=$1`, id).Scan(&s.ID, &s.SourceChatID, &s.TargetChatID, &s.OwnerID, &s.MessageID, &s.ExpiresAt, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(data, &s.View)
	return &s, err
}
