package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"testing"

	"cs2predictor/internal/platform/common"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestTransportMetricsBoundedAndFailures(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	for _, tc := range []struct {
		host             string
		code             int
		err              error
		provider, result string
	}{
		{"api.oddspapi.io", 429, nil, "oddspapi", "rate_limited"},
		{"api.telegram.org", 403, nil, "telegram", "client_error"},
		{"secret.example", 0, errors.New("secret"), "other", "transport_error"},
		{"eviloddspapi.io", 503, nil, "other", "server_error"},
	} {
		tr := m.InstrumentTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			if tc.err != nil {
				return nil, tc.err
			}
			return &http.Response{StatusCode: tc.code, Body: http.NoBody}, nil
		}))
		resp, _ := tr.RoundTrip(&http.Request{URL: &url.URL{Scheme: "https", Host: tc.host, Path: "/secret-token", RawQuery: "apiKey=secret"}})
		if resp != nil {
			_ = resp.Body.Close()
		}
		if got := testutil.ToFloat64(m.ClientRequests.WithLabelValues(tc.provider, tc.result)); got != 1 {
			t.Fatalf("%s: %v", tc.result, got)
		}
	}
}
func TestJobTimeoutAndPanicMetrics(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.ObserveJob(ctx, "test", func(context.Context) {})
	if testutil.ToFloat64(m.JobRuns.WithLabelValues("test", "canceled")) != 1 {
		t.Fatal("missing cancellation")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panic swallowed")
			}
		}()
		m.ObserveJob(context.Background(), "test", func(context.Context) { panic("test") })
	}()
	if testutil.ToFloat64(m.JobRunning.WithLabelValues("test")) != 0 {
		t.Fatal("inflight leaked")
	}
	if testutil.ToFloat64(m.JobRuns.WithLabelValues("test", "panic")) != 1 {
		t.Fatal("missing panic")
	}
}
func TestDeadLetterMetricsClearResolvedGroups(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry())
	store := &fakeDeadLetters{groups: []common.DeadLetterGroup{{EventType: "test", Count: 2}}}
	w := DeadLetterWatch{Store: store, Metrics: m, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	w.Check(context.Background())
	store.groups = nil
	w.Check(context.Background())
	if testutil.ToFloat64(m.DeadLetters.WithLabelValues("test")) != 0 {
		t.Fatal("stale dead letter count")
	}
}
func TestSQLLabelsNeverContainSQL(t *testing.T) {
	for _, sql := range []string{"-- secret\nSELECT 'token'", "arbitrary secret", ""} {
		if sqlOperation(sql) != "OTHER" {
			t.Fatal(sql)
		}
	}
	if sqlOperation(" select secret from users") != "SELECT" {
		t.Fatal("select classification")
	}
}

func TestBusinessMetricLabelsBounded(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry())
	m.RecordBusiness("result_acknowledgement", "success", 0, 3)
	if testutil.ToFloat64(m.BusinessItems.WithLabelValues("result_acknowledgement")) != 3 {
		t.Fatal("missing receipt recovery count")
	}
	m.RecordBusiness("chat-123-secret", "unexpected-secret", 0, 2)
	if testutil.ToFloat64(m.BusinessCalls.WithLabelValues("other", "other")) != 1 {
		t.Fatal("unbounded label")
	}
	if testutil.ToFloat64(m.BusinessItems.WithLabelValues("other")) != 2 {
		t.Fatal("missing handled items")
	}
}
