package donation

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
	"testing"
	"time"
)

type memoryStore struct {
	invoice Invoice
	writes  int
}

func (m *memoryStore) Create(_ context.Context, i Invoice) error {
	m.invoice = i
	m.writes++
	return nil
}
func (m *memoryStore) Find(_ context.Context, id uuid.UUID) (*Invoice, error) {
	if id != m.invoice.ID {
		return nil, nil
	}
	return &m.invoice, nil
}
func (m *memoryStore) Paid(_ context.Context, id uuid.UUID, user common.UserID, stars int, charge string) error {
	if id != m.invoice.ID || user != m.invoice.UserID || stars != m.invoice.Stars {
		return ErrInvalid
	}
	m.invoice.ChargeID = charge
	return nil
}

func (m *memoryStore) Approve(_ context.Context, id uuid.UUID, user common.UserID, stars int, checkoutID string, after time.Time) (bool, error) {
	i := &m.invoice
	if i.ID != id || i.UserID != user || i.Stars != stars || i.ChargeID != "" || !i.CreatedAt.After(after) || (i.CheckoutID != "" && i.CheckoutID != checkoutID) {
		return false, nil
	}
	i.CheckoutID = checkoutID
	return true, nil
}

type invoiceGateway struct {
	payload string
	stars   int
	locale  common.LocaleCode
}

func (g *invoiceGateway) CreateDonationInvoice(_ context.Context, payload string, stars int, locale common.LocaleCode) (string, error) {
	g.payload = payload
	g.stars = stars
	g.locale = locale
	return "https://t.me/$test", nil
}
func TestInvoiceCheckoutAndReceipt(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	store := &memoryStore{}
	gateway := &invoiceGateway{}
	service := Service{Store: store, Gateway: gateway, Clock: common.FixedClock(now)}
	user := common.UserID{Value: 7}
	for _, amount := range []int{-1, 0, MaxStars + 1} {
		if _, err := service.Invoice(ctx, user, amount, common.LocaleRU); err != ErrInvalid {
			t.Fatalf("invalid amount accepted: %d", amount)
		}
	}
	if store.writes != 0 {
		t.Fatal("invalid invoice persisted")
	}
	if _, err := service.Invoice(ctx, user, 50, common.LocaleEN); err != nil {
		t.Fatal(err)
	}
	if gateway.locale != common.LocaleEN || gateway.stars != 50 || gateway.payload != store.invoice.ID.String() {
		t.Fatal("invoice mismatch")
	}
	for _, tc := range []struct {
		payload  string
		user     common.UserID
		currency string
		amount   int
		want     bool
	}{
		{gateway.payload, user, "XTR", 50, true}, {gateway.payload, common.UserID{Value: 8}, "XTR", 50, false}, {gateway.payload, user, "USD", 50, false}, {gateway.payload, user, "XTR", 51, false}, {"invalid", user, "XTR", 50, false},
	} {
		got, err := service.Checkout(ctx, tc.payload, tc.user, tc.currency, tc.amount, "checkout")
		if err != nil || got != tc.want {
			t.Fatalf("checkout: %v %v", got, err)
		}
	}
	service.Clock = common.FixedClock(now.Add(24 * time.Hour))
	if ok, _ := service.Checkout(ctx, gateway.payload, user, "XTR", 50, "checkout"); ok {
		t.Fatal("expired invoice accepted")
	}
	service.Clock = common.FixedClock(now)
	if err := service.Paid(ctx, gateway.payload, user, "XTR", 50, "charge"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := service.Checkout(ctx, gateway.payload, user, "XTR", 50, "checkout"); ok {
		t.Fatal("paid invoice accepted twice")
	}
}
