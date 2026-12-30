package httpapi

import (
	"net/http"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// Personal endpoints check Telegram's signature and launch age before checking the
// access grant.
//
// Return 401 for an untrusted launch without revealing access state. Once identity is
// verified, return 403 with the grant status if access hasn't been approved.

// miniAppHandler is a handler that runs with a verified user.
type miniAppHandler func(w http.ResponseWriter, r *http.Request, user authenticatedUser)

// withMiniAppAuth verifies the launch and requires an open door.
func withMiniAppAuth(deps MiniAppDeps, next miniAppHandler) http.Handler {
	return authenticate(deps, true, next)
}

// withMiniAppAuthAllowingClosed verifies the launch but lets somebody
// without access through — the endpoints about access itself, which
// otherwise could never be reached by the people who need them.
func withMiniAppAuthAllowingClosed(deps MiniAppDeps, next miniAppHandler) http.Handler {
	return authenticate(deps, false, next)
}

func authenticate(deps MiniAppDeps, requireAccess bool, next miniAppHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if deps.BotToken == "" || deps.Stats == nil || deps.Access == nil || deps.Clock == nil {
			http.Error(w, errMiniAppUnavailable.Error(), http.StatusServiceUnavailable)
			return
		}
		raw := initDataFromRequest(r.Header.Get("Authorization"), r.URL.Query().Get("init_data"))
		profile, err := VerifyInitData(raw, deps.BotToken, deps.Clock.Now())
		if err != nil {
			// No detail, no logging of the payload: a rejected launch is
			// somebody's credentials-shaped string, and neither the
			// response nor the log is a place to keep it.
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		user := authenticatedUser{ID: common.UserID{Value: profile.ID}, Profile: profile, Locale: common.LocaleRU}
		if strings.EqualFold(strings.Split(profile.LanguageCode, "-")[0], "en") {
			user.Locale = common.LocaleEN
		}
		if deps.Locales != nil {
			locale, err := deps.Locales.UserLocale(r.Context(), user.ID)
			if err != nil {
				miniAppError(w, deps.Log, "locale lookup failed", err)
				return
			}
			if locale != nil {
				user.Locale = common.LocaleFrom(string(*locale))
			}
		}
		w.Header().Set("Content-Language", user.Locale.Language())

		if requireAccess {
			status, operator, err := miniAppStatus(r.Context(), deps, user.ID)
			if err != nil {
				miniAppError(w, deps.Log, "access lookup failed", err)
				return
			}
			if !operator && status != chat.MiniAppGranted {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				writeJSONBody(w, accessDTO{Status: string(status), Operator: false})
				if deps.Log != nil {
					deps.Log.Info("mini app access refused", "status", status)
				}
				return
			}
		}
		next(w, r, user)
	})
}
