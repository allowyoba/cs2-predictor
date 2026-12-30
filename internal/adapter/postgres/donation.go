package postgres

import (
	"context"
	"cybersport-predictor/internal/domain/donation"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"time"
)

type DonationRepository struct{ pool *pgxpool.Pool }

func NewDonationRepository(pool *pgxpool.Pool) *DonationRepository {
	return &DonationRepository{pool: pool}
}
func (r *DonationRepository) Create(ctx context.Context, i donation.Invoice) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		if err := ensureUser(ctx, ex, i.UserID); err != nil {
			return err
		}
		if _, err := ex.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, fmt.Sprintf("donation_invoice:%d", i.UserID.Value)); err != nil {
			return err
		}
		var recent int
		if err := ex.QueryRow(ctx, `SELECT count(*) FROM donation_invoice WHERE user_id=$1 AND created_at >= $2`, i.UserID.Value, i.CreatedAt.Add(-time.Minute)).Scan(&recent); err != nil {
			return err
		}
		if recent >= 5 {
			return donation.ErrRateLimited
		}
		_, err := ex.Exec(ctx, `INSERT INTO donation_invoice(id,user_id,stars,created_at) VALUES ($1,$2,$3,$4)`, i.ID, i.UserID.Value, i.Stars, i.CreatedAt)
		return err
	})
}
func (r *DonationRepository) Find(ctx context.Context, id uuid.UUID) (*donation.Invoice, error) {
	var i donation.Invoice
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT id,user_id,stars,created_at,coalesce(telegram_charge_id,'') FROM donation_invoice WHERE id=$1`, id).Scan(&i.ID, &i.UserID.Value, &i.Stars, &i.CreatedAt, &i.ChargeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &i, err
}
func (r *DonationRepository) Paid(ctx context.Context, id uuid.UUID, userID common.UserID, stars int, chargeID string) error {
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE donation_invoice SET telegram_charge_id=$4,paid_at=coalesce(paid_at,now()) WHERE id=$1 AND user_id=$2 AND stars=$3 AND (telegram_charge_id IS NULL OR telegram_charge_id=$4)`, id, userID.Value, stars, chargeID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return donation.ErrInvalid
	}
	return nil
}

func (r *DonationRepository) Approve(ctx context.Context, id uuid.UUID, userID common.UserID, stars int, checkoutID string, createdAfter time.Time) (bool, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE donation_invoice SET checkout_query_id=$4
 WHERE id=$1 AND user_id=$2 AND stars=$3 AND created_at>$5 AND telegram_charge_id IS NULL
 AND (checkout_query_id IS NULL OR checkout_query_id=$4)`, id, userID.Value, stars, checkoutID, createdAfter)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
