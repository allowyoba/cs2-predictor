package telegram

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"sync"
)

var donationTexts = sync.OnceValues(LoadTexts)

func (c *Client) CreateDonationInvoice(ctx context.Context, payload string, stars int, locale common.LocaleCode) (string, error) {
	texts, err := donationTexts()
	if err != nil {
		return "", err
	}
	raw, err := c.Call(ctx, "createInvoiceLink", map[string]any{"title": texts.Get("support.invoice_title", locale), "description": texts.Get("support.note", locale), "payload": payload, "provider_token": "", "currency": "XTR", "prices": []map[string]any{{"label": texts.Get("support.price_label", locale), "amount": stars}}})
	if err != nil {
		return "", err
	}
	var link string
	if err := json.Unmarshal(raw, &link); err != nil {
		return "", err
	}
	return link, nil
}
func (h *UpdateHandler) preCheckout(ctx context.Context, q *PreCheckoutQuery) error {
	accepted := false
	if h.Donations != nil {
		ok, err := h.Donations.Checkout(ctx, q.InvoicePayload, common.UserID{Value: q.From.ID}, q.Currency, q.TotalAmount, q.ID)
		if err != nil && h.Log != nil {
			h.Log.Error("donation checkout lookup failed", "error", err)
		}
		accepted = err == nil && ok
	}
	payload := map[string]any{"pre_checkout_query_id": q.ID, "ok": accepted}
	if !accepted {
		payload["error_message"] = h.Texts.Get("support.checkout_unavailable", h.resolveUserLocale(ctx, common.UserID{Value: q.From.ID}, &q.From))
	}
	_, err := h.Client.Call(ctx, "answerPreCheckoutQuery", payload)
	return err
}
func (h *UpdateHandler) donationPaid(ctx context.Context, msg *Message) error {
	if h.Donations == nil || msg.From == nil {
		return newValidationError("donations unavailable")
	}
	payment := msg.SuccessfulPayment
	return h.Donations.Paid(ctx, payment.InvoicePayload, common.UserID{Value: msg.From.ID}, payment.Currency, payment.TotalAmount, payment.TelegramPaymentChargeID)
}
