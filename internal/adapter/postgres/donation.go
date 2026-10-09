package postgres

import (
	"context"
	"cs2predictor/internal/domain/donation"
	"cs2predictor/internal/platform/common"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type DonationRepository struct{ pool *pgxpool.Pool }

func NewDonationRepository(pool *pgxpool.Pool) *DonationRepository {
	return &DonationRepository{pool: pool}
}
func (r *DonationRepository) Create(ctx context.Context, i donation.Invoice) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO donation_invoice(id,user_id,stars,created_at) VALUES ($1,$2,$3,$4)`, i.ID, i.UserID.Value, i.Stars, i.CreatedAt)
	return err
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
