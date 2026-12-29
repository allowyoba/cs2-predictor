package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TelegramPacing commits reservations independently of any business transaction.
type TelegramPacing struct{ Pool *pgxpool.Pool }

func (p TelegramPacing) Reserve(ctx context.Context, dest int64, global, local time.Duration, limit int) (time.Duration, error) {
	var micros int64
	err := p.Pool.QueryRow(ctx, "SELECT telegram_reserve($1,$2,$3,$4)", dest, global, local, limit).Scan(&micros)
	return time.Duration(micros) * time.Microsecond, err
}

func (p TelegramPacing) Cooldown(ctx context.Context, dest int64, delay time.Duration) error {
	_, err := p.Pool.Exec(ctx, `INSERT INTO telegram_pacing(destination,next_at,expires_at)
 SELECT $1,d,CASE WHEN $1::bigint=0 THEN 'infinity'::timestamptz ELSE d+interval '30 minutes' END
 FROM (SELECT clock_timestamp()+$2::interval AS d) v
 ON CONFLICT (destination) DO UPDATE SET next_at=greatest(telegram_pacing.next_at,excluded.next_at),
 expires_at=greatest(telegram_pacing.expires_at,excluded.expires_at)`, dest, delay)
	return err
}
