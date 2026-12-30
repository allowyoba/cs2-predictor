package telegram

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDonationInvoiceUsesStarsAndSinglePrice(t *testing.T) {
	var payload struct {
		Currency      string `json:"currency"`
		ProviderToken string `json:"provider_token"`
		Payload       string `json:"payload"`
		Description   string `json:"description"`
		Prices        []struct {
			Amount int `json:"amount"`
		} `json:"prices"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bott/createInvoiceLink" {
			t.Errorf("wrong method: %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":"https://t.me/$test"}`))
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "t"}, server.Client())
	link, err := client.CreateDonationInvoice(context.Background(), "invoice-id", 50, common.LocaleRU)
	if err != nil || link != "https://t.me/$test" {
		t.Fatalf("invoice: %s %v", link, err)
	}
	if payload.Currency != "XTR" || payload.ProviderToken != "" || payload.Payload != "invoice-id" || payload.Description != "боту на vps и api" || len(payload.Prices) != 1 || payload.Prices[0].Amount != 50 {
		t.Fatalf("invalid Stars payload: %+v", payload)
	}
}
func TestCheckoutUnavailableIsAnsweredRatherThanIgnored(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	if err := handler.preCheckout(context.Background(), &PreCheckoutQuery{ID: "checkout"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0]["__method"] != "answerPreCheckoutQuery" || (*calls)[0]["ok"] != false {
		t.Fatalf("checkout reply: %+v", *calls)
	}
}

func TestDonationInvoiceLocalizesAllPaymentMetadata(t *testing.T) {
	var payload struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Prices      []struct {
			Label string `json:"label"`
		} `json:"prices"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":"https://t.me/$test"}`))
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "t"}, server.Client())
	if _, err := client.CreateDonationInvoice(context.Background(), "invoice-id", 50, common.LocaleEN); err != nil {
		t.Fatal(err)
	}
	if payload.Title != "Bot support" || payload.Description != "for the bot's VPS and API" || len(payload.Prices) != 1 || payload.Prices[0].Label != "Support" {
		t.Fatalf("unlocalized metadata: %+v", payload)
	}
}

func TestCheckoutRefusalUsesPersonalLanguage(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	handler, _ := newTestHandler(t, server)
	if err := handler.Chats.SetUserLocale(context.Background(), common.UserID{Value: 42}, common.LocaleEN); err != nil {
		t.Fatal(err)
	}
	if err := handler.preCheckout(context.Background(), &PreCheckoutQuery{ID: "checkout", From: User{ID: 42}}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0]["error_message"] != "This invoice is unavailable. Open support in the Mini App again." {
		t.Fatalf("unlocalized refusal: %+v", *calls)
	}
}
