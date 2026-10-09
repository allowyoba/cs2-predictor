package donation

import (
	"context"
	"cs2predictor/internal/platform/common"
	"errors"
	"github.com/google/uuid"
	"time"
)

var ErrInvalid = errors.New("invalid donation")

const MaxStars = 2500

type Invoice struct {
	ID        uuid.UUID
	UserID    common.UserID
	Stars     int
	CreatedAt time.Time
	ChargeID  string
}
type Repository interface {
	Create(ctx context.Context, invoice Invoice) error
	Find(ctx context.Context, id uuid.UUID) (*Invoice, error)
	Paid(ctx context.Context, id uuid.UUID, userID common.UserID, stars int, chargeID string) error
}
type Gateway interface {
	CreateDonationInvoice(ctx context.Context, payload string, stars int) (string, error)
}

type Service struct {
	Store   Repository
	Gateway Gateway
	Clock   common.Clock
}

func (s *Service) Invoice(ctx context.Context, userID common.UserID, stars int) (string, error) {
	if stars < 1 || stars > MaxStars || userID.Value <= 0 {
		return "", ErrInvalid
	}
	invoice := Invoice{ID: uuid.New(), UserID: userID, Stars: stars, CreatedAt: s.Clock.Now()}
	if err := s.Store.Create(ctx, invoice); err != nil {
		return "", err
	}
	return s.Gateway.CreateDonationInvoice(ctx, invoice.ID.String(), stars)
}
func (s *Service) Checkout(ctx context.Context, payload string, userID common.UserID, currency string, stars int) (bool, error) {
	id, err := uuid.Parse(payload)
	if err != nil {
		return false, nil
	}
	invoice, err := s.Store.Find(ctx, id)
	if err != nil {
		return false, err
	}
	return invoice != nil && currency == "XTR" && invoice.UserID == userID && invoice.Stars == stars && invoice.ChargeID == "" && invoice.CreatedAt.Add(24*time.Hour).After(s.Clock.Now()), nil
}
func (s *Service) Paid(ctx context.Context, payload string, userID common.UserID, currency string, stars int, chargeID string) error {
	id, err := uuid.Parse(payload)
	if err != nil || currency != "XTR" || chargeID == "" {
		return ErrInvalid
	}
	return s.Store.Paid(ctx, id, userID, stars, chargeID)
}
