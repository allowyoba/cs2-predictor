package httpapi

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"golang.org/x/time/rate"

	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/platform/common"
)

// statusRecorder captures the status code an inner handler wrote (defaulting
// to 200, matching http.ResponseWriter's own behavior when WriteHeader is
// never called explicitly) so middleware can label metrics/logs by outcome.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusRecorder) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// withObservability wraps next with panic recovery — a single malformed
// Telegram update or a bug in a handler must not crash the whole process —
// plus Prometheus request-count/duration metrics labeled by route.
func withObservability(route string, next http.Handler, metrics *app.Metrics, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(app.WithDatabaseRoute(r.Context(), route))
		method := r.Method
		switch method {
		case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS":
		default:
			method = "OTHER"
		}
		metrics.HTTPInflight.WithLabelValues(route).Inc()
		defer metrics.HTTPInflight.WithLabelValues(route).Dec()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		section := navigationSection(route, method)
		if route == "miniapp_admin" && r.URL.Query().Get("view") == "entry" {
			// Profile visibility probe. No administration screen was opened.
			section = ""
		}
		var observation *common.Navigation
		if section != "" {
			ctx, n := common.ObserveNavigation(r.Context())
			r, observation = r.WithContext(ctx), n
		}
		start := time.Now()
		defer func() {
			status := rec.status
			if p := recover(); p != nil {
				status = http.StatusInternalServerError
				if log != nil {
					log.Error("panic recovered in http handler", "route", route)
				}
				metrics.HTTPPanics.WithLabelValues(route).Inc()
				if !rec.wroteHeader {
					rec.WriteHeader(http.StatusInternalServerError)
				}
			}
			metrics.HTTPRequests.WithLabelValues(route, method, strconv.Itoa(rec.status)).Inc()
			recordScreenRequest(metrics, section, status, observation)
			metrics.HTTPDuration.WithLabelValues(route, method).Observe(time.Since(start).Seconds())
		}()
		next.ServeHTTP(rec, r)
	})
}

// withRateLimit wraps next with a global (not per-client — Telegram's own
// servers call this webhook, so there's no meaningful per-caller identity to
// key a limiter on) token-bucket rate limiter: defense in depth beyond the
// webhook secret check, in case that secret ever leaks. A non-positive
// RequestsPerSecond disables the limiter entirely.
func withRateLimit(next http.Handler, cfg app.WebhookRateLimitConfig) http.Handler {
	if cfg.RequestsPerSecond <= 0 {
		return next
	}
	burst := cfg.Burst
	if burst < 1 {
		// rate.NewLimiter with burst 0 rejects every request,
		// forever (the bucket never holds a token to spend) — a
		// WEBHOOK_RATE_LIMIT_BURST=0 misconfiguration would otherwise take
		// the whole webhook down silently, with no error at startup.
		burst = 1
	}
	limiter := rate.NewLimiter(rate.Limit(cfg.RequestsPerSecond), burst)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !limiter.Allow() {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

var miniAppReadSections = map[string]string{
	"miniapp_election": "election", "miniapp_awards": "awards",
	"miniapp_dashboard": "dashboard", "miniapp_active": "active", "miniapp_schedule": "schedule", "miniapp_playoffs": "playoffs",
	"miniapp_chats": "chats", "miniapp_history": "history", "miniapp_results": "results", "miniapp_segments": "segments",
	"miniapp_settings": "settings", "miniapp_chat_settings": "settings", "miniapp_admin": "admin", "miniapp_duels": "duels", "miniapp_league": "league", "miniapp_weekly": "weekly",
	"miniapp_progress": "progress", "miniapp_records": "records",
	"miniapp_favorites": "favorites", "miniapp_comparison": "comparison",
}

func navigationSection(route, method string) string {
	switch {
	case method == http.MethodGet:
		return miniAppReadSections[route]
	case method == http.MethodPost && route == "miniapp_menu":
		return "menu"
	default:
		return ""
	}
}

func recordScreenRequest(m *app.Metrics, section string, status int, observation *common.Navigation) {
	if section == "" {
		return
	}
	result := observation.Result()
	switch {
	case status == http.StatusUnauthorized:
		result = "unauthenticated"
	case status == http.StatusForbidden:
		result = "denied"
	case status == http.StatusBadRequest || status == http.StatusNotFound:
		result = "invalid"
	case status >= 400:
		result = "error"
	}
	m.RecordNavigation("miniapp", section, result)
}
