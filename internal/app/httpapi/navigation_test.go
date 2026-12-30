package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func TestScreenReadsAreBounded(t *testing.T) {
	m := app.NewMetrics(prometheus.NewRegistry())
	recordScreenRequest(m, navigationSection("miniapp_active", "GET"), 200, nil)
	recordScreenRequest(m, navigationSection("miniapp_active", "GET"), 403, nil)
	recordScreenRequest(m, navigationSection("miniapp_settings", "PATCH"), 200, nil)
	recordScreenRequest(m, navigationSection("miniapp_untrusted", "GET"), 200, nil)
	if testutil.ToFloat64(m.Navigation.WithLabelValues("miniapp", "active", "ok")) != 1 ||
		testutil.ToFloat64(m.Navigation.WithLabelValues("miniapp", "active", "denied")) != 1 ||
		testutil.CollectAndCount(m.Navigation) != 2 {
		t.Fatal("missing read or raw route leaked")
	}
}

type navigationMenu struct{ result string }

func (m navigationMenu) Menu(ctx context.Context, _ common.UserID, _ common.LocaleCode, _ common.MenuAction) (common.MenuView, error) {
	var view common.MenuView
	switch m.result {
	case "access":
		return view, chat.ErrAccessDenied
	case "refuse":
		common.DenyNavigation(ctx)
	case "expired":
		common.InvalidateNavigation(ctx)
	case "bad":
		return view, common.ErrInvalidMenuAction
	case "error":
		common.DenyNavigation(ctx)
		return view, errors.New("temporary failure")
	}
	return view, nil
}

func TestNavigationThroughMiniAppRouter(t *testing.T) {
	signed := signInitData(t, "{\"id\":42}", time.Now())
	expired := signInitData(t, "{\"id\":42}", time.Now().Add(-InitDataMaxAge-time.Minute))
	for _, tc := range []struct {
		name, method, path, token, menu, section, result string
		status                                           int
	}{
		{"diagnostic GET", "GET", "dashboard", "", "", "dashboard", "unauthenticated", 401},
		{"expired launch", "POST", "menu", expired, "", "menu", "unauthenticated", 401},
		{"unsigned POST", "POST", "menu", "", "", "menu", "unauthenticated", 401},
		{"successful action", "POST", "menu", signed, "", "menu", "ok", 200},
		{"revoked role", "POST", "menu", signed, "access", "menu", "denied", 403},
		{"refusal screen", "POST", "menu", signed, "refuse", "menu", "denied", 200},
		{"expired action", "POST", "menu", signed, "expired", "menu", "invalid", 200},
		{"invalid route", "POST", "menu", signed, "bad", "menu", "invalid", 400},
		{"service error", "POST", "menu", signed, "error", "menu", "error", 500},
		{"admin unavailable", "GET", "admin", signed, "access", "admin", "denied", 200},
		{"eligibility probe", "GET", "admin?view=entry", signed, "access", "", "", 200},
		{"dashboard", "GET", "dashboard", signed, "", "dashboard", "ok", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := prometheus.NewRegistry()
			m := app.NewMetrics(reg)
			handler := NewRouter(RouterDeps{Webhook: http.NotFoundHandler(), Registry: reg, Metrics: m, Log: slog.Default(), MiniApp: grantedDeps(), Menu: navigationMenu{tc.menu}})
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, settingsRequest(t, tc.method, "/api/miniapp/v1/me/"+tc.path, tc.token, common.MenuAction{Callback: "d:home"}))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d", w.Code, tc.status)
			}
			if tc.section == "" {
				if testutil.CollectAndCount(m.Navigation) != 0 {
					t.Fatal("profile visibility probe counted as screen visit")
				}
				return
			}
			if testutil.CollectAndCount(m.Navigation) != 1 || testutil.ToFloat64(m.Navigation.WithLabelValues("miniapp", tc.section, tc.result)) != 1 {
				t.Fatal("navigation count or category is wrong")
			}
		})
	}
}

func TestNavigationRecordsPartialResponseFailureWithoutPayload(t *testing.T) {
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	metrics := app.NewMetrics(prometheus.NewRegistry())
	handler := withObservability("miniapp_menu", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		panic("sensitive fixture")
	}), metrics, log)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/me/menu", nil))
	if w.Code != http.StatusOK || testutil.ToFloat64(metrics.Navigation.WithLabelValues("miniapp", "menu", "error")) != 1 {
		t.Error("failed response was marked as successful navigation")
	}
	w = httptest.NewRecorder()
	miniAppError(w, log, "settings unavailable", errors.New("sensitive fixture"))
	if strings.Contains(logs.String()+w.Body.String(), "sensitive fixture") || !strings.Contains(logs.String(), "error_type") {
		t.Error("mini app diagnostics included upstream data or missed the error type")
	}
}
