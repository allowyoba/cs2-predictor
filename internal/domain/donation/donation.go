package donation

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"github.com/google/uuid"
	"time"
)

var ErrInvalid = errors.New("invalid donation")
var ErrRateLimited = errors.New("too many donation invoices")

const MaxStars = 2500

type Invoice struct {
	ID         uuid.UUID
	UserID     common.UserID
	Stars      int
	CreatedAt  time.Time
	ChargeID   string
	CheckoutID string
}
type Repository interface {
	Create(ctx context.Context, invoice Invoice) error
	Find(ctx context.Context, id uuid.UUID) (*Invoice, error)
	Approve(ctx context.Context, id uuid.UUID, userID common.UserID, stars int, checkoutID string, createdAfter time.Time) (bool, error)
	Paid(ctx context.Context, id uuid.UUID, userID common.UserID, stars int, chargeID string) error
}
type Gateway interface {
	CreateDonationInvoice(ctx context.Context, payload string, stars int, locale common.LocaleCode) (string, error)
}

type Service struct {
	Store   Repository
	Gateway Gateway
	Clock   common.Clock
}

func (s *Service) Invoice(ctx context.Context, userID common.UserID, stars int, locale common.LocaleCode) (string, error) {
	if stars < 1 || stars > MaxStars || userID.Value <= 0 {
		return "", ErrInvalid
	}
	invoice := Invoice{ID: uuid.New(), UserID: userID, Stars: stars, CreatedAt: s.Clock.Now()}
	if err := s.Store.Create(ctx, invoice); err != nil {
		return "", err
	}
	return s.Gateway.CreateDonationInvoice(ctx, invoice.ID.String(), stars, locale)
}
func (s *Service) Checkout(ctx context.Context, payload string, userID common.UserID, currency string, stars int, checkoutID string) (bool, error) {
	id, err := uuid.Parse(payload)
	if err != nil || currency != "XTR" || checkoutID == "" || userID.Value <= 0 || stars < 1 || stars > MaxStars {
		return false, nil
	}
	return s.Store.Approve(ctx, id, userID, stars, checkoutID, s.Clock.Now().Add(-24*time.Hour))
}
func (s *Service) Paid(ctx context.Context, payload string, userID common.UserID, currency string, stars int, chargeID string) error {
	id, err := uuid.Parse(payload)
	if err != nil || currency != "XTR" || chargeID == "" {
		return ErrInvalid
	}
	return s.Store.Paid(ctx, id, userID, stars, chargeID)
}
