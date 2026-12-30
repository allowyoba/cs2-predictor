package httpapi

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/donation"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type stubDonation struct {
	user   common.UserID
	stars  int
	locale common.LocaleCode
}

func (s *stubDonation) Invoice(_ context.Context, user common.UserID, stars int, locale common.LocaleCode) (string, error) {
	s.user = user
	s.stars = stars
	s.locale = locale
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

func TestDonationUsesPersonalLocaleAndSignedLaunchFallback(t *testing.T) {
	for _, tc := range []struct {
		name, language string
		stored         *common.LocaleCode
		want           common.LocaleCode
	}{
		{"saved English wins", "ru", localePointer(common.LocaleEN), common.LocaleEN},
		{"saved Russian wins", "en", localePointer(common.LocaleRU), common.LocaleRU},
		{"signed English fallback", "en", nil, common.LocaleEN},
		{"unsupported fallback", "de", nil, common.LocaleRU},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway := &stubDonation{}
			deps := miniAppTestDeps(&stubAccess{access: map[int64]chat.MiniAppStatus{42: chat.MiniAppGranted}}, &stubMiniAppStats{})
			store := newStubSettings()
			store.locale = tc.stored
			store.managed = []chat.Settings{{Locale: common.LocaleRU}}
			deps.Locales = store
			deps.Donations = gateway
			signed := signInitData(t, `{"id":42,"language_code":"`+tc.language+`"}`, time.Now())
			req := httptest.NewRequest("POST", "/api/miniapp/v1/me/support/invoice", strings.NewReader(`{"stars":50}`))
			req.Header.Set("Authorization", "tma "+signed)
			out := httptest.NewRecorder()
			donationInvoiceHandler(deps).ServeHTTP(out, req)
			if out.Code != 200 || gateway.locale != tc.want || out.Header().Get("Content-Language") != tc.want.Language() {
				t.Fatalf("wrong language: %d %s %+v", out.Code, out.Body, gateway)
			}
		})
	}
}
func localePointer(locale common.LocaleCode) *common.LocaleCode { return &locale }

func TestResultsLabelsUseThePersonalLocale(t *testing.T) {
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		_, label := periodKeyAndLabel(scoring.ForMonth(2026, time.October), locale)
		_, all := periodKeyAndLabel(scoring.AllTime(), locale)
		months, _ := availablePeriods([]scoring.StatsMonth{{Year: 2026, Month: time.October}}, locale)
		want, allWant := "Октябрь 2026", "За всё время"
		if locale == common.LocaleEN {
			want, allWant = "October 2026", "All time"
		}
		if label != want || all != allWant || months[0].Label != want {
			t.Fatalf("%s: %s / %s / %+v", locale, label, all, months)
		}
	}
}
