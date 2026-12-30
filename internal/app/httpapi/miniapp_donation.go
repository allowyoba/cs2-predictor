package httpapi

import (
	"context"
	"cybersport-predictor/internal/domain/donation"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

type MiniAppDonation interface {
	Invoice(ctx context.Context, userID common.UserID, stars int, locale common.LocaleCode) (string, error)
}

func donationInvoiceHandler(deps MiniAppDeps) http.Handler {
	return withMiniAppAuth(deps, func(w http.ResponseWriter, r *http.Request, user authenticatedUser) {
		if deps.Donations == nil {
			http.Error(w, "support unavailable", http.StatusServiceUnavailable)
			return
		}
		var body struct {
			Stars int `json:"stars"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			http.Error(w, "invalid amount", http.StatusBadRequest)
			return
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			http.Error(w, "invalid amount", http.StatusBadRequest)
			return
		}
		link, err := deps.Donations.Invoice(r.Context(), user.ID, body.Stars, user.Locale)
		if errors.Is(err, donation.ErrRateLimited) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "try again later", http.StatusTooManyRequests)
			return
		}
		if errors.Is(err, donation.ErrInvalid) {
			http.Error(w, "invalid amount", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "invoice unavailable", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]string{"url": link})
	})
}
