package httpapi

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/donation"
	"cs2predictor/internal/platform/common"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type stubDonation struct {
	user  common.UserID
	stars int
}

func (s *stubDonation) Invoice(_ context.Context, user common.UserID, stars int) (string, error) {
	s.user = user
	s.stars = stars
	if stars < 1 || stars > donation.MaxStars {
		return "", donation.ErrInvalid
	}
	return "https://t.me/$test", nil
}
func TestDonationRequiresSignatureAndBindsBuyer(t *testing.T) {
	gateway := &stubDonation{}
	deps := miniAppTestDeps(&stubAccess{access: map[int64]chat.MiniAppStatus{42: chat.MiniAppGranted}}, &stubMiniAppStats{})
	deps.Donations = gateway
	handler := donationInvoiceHandler(deps)
	signed := signInitData(t, `{"id":42,"first_name":"A"}`, time.Now())
	for _, tc := range []struct {
		auth, body string
		code       int
	}{
		{"", `{"stars":50}`, 401}, {signed, `{"stars":50,"user_id":99}`, 400}, {signed, `{"stars":50} {}`, 400}, {signed, `{"stars":0}`, 400}, {signed, `{"stars":50}`, 200},
	} {
		req := httptest.NewRequest("POST", "/api/miniapp/v1/me/support/invoice", strings.NewReader(tc.body))
		req.Header.Set("Authorization", "tma "+tc.auth)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != tc.code {
			t.Fatalf("%s: %d %s", tc.body, out.Code, out.Body)
		}
	}
	if gateway.user.Value != 42 || gateway.stars != 50 {
		t.Fatalf("buyer mismatch: %+v", gateway)
	}
}
