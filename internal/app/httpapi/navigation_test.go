package httpapi

import (
	"cs2predictor/internal/app"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"testing"
)

func TestScreenReadsAreBounded(t *testing.T) {
	m := app.NewMetrics(prometheus.NewRegistry())
	recordScreenRequest(m, "miniapp_active", "GET", 200)
	recordScreenRequest(m, "miniapp_active", "GET", 403)
	recordScreenRequest(m, "miniapp_settings", "PATCH", 200)
	recordScreenRequest(m, "miniapp_untrusted", "GET", 200)
	if testutil.ToFloat64(m.Navigation.WithLabelValues("miniapp", "active", "ok")) != 1 ||
		testutil.ToFloat64(m.Navigation.WithLabelValues("miniapp", "active", "denied")) != 1 ||
		testutil.CollectAndCount(m.Navigation) != 2 {
		t.Fatal("missing read or raw route leaked")
	}
}
