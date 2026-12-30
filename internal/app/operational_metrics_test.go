package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/platform/common"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAlertCountersStartAtZero(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	m.RegisterJob("example")
	check := func(value string) {
		t.Helper()
		expected := `# HELP bot_business_operations_total Business operation outcomes; counts calls, not unique entities.
# TYPE bot_business_operations_total counter
bot_business_operations_total{operation="poll_deadline_lock",result="timeout"} ` + value + `
# HELP odds_fetches_total Odds cache, quota and remote fetch outcomes.
# TYPE odds_fetches_total counter
odds_fetches_total{result="quota_exhausted"} ` + value + `
# HELP scheduled_job_runs_total Callback completions; returned does not imply business success.
# TYPE scheduled_job_runs_total counter
scheduled_job_runs_total{job="example",result="timeout"} ` + value + "\n"
		if err := testutil.GatherAndCompare(reg, strings.NewReader(expected),
			"bot_business_operations_total", "odds_fetches_total", "scheduled_job_runs_total"); err != nil {
			t.Fatal(err)
		}
	}
	check("0")
	if n, err := testutil.GatherAndCount(reg, "scheduled_job_last_run_timestamp_seconds", "scheduled_job_running", "scheduled_job_duration_seconds"); n != 0 || err != nil {
		t.Fatalf("job activity before first run: %d, %v", n, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	m.ObserveJob(ctx, "example", func(context.Context) {})
	m.RecordBusiness("poll_deadline_lock", "timeout", time.Second, 0)
	m.RecordOddsFetch("quota_exhausted")
	m.RegisterJob("example")
	check("1")
}

func TestHTTPAlertCountersStartAtZero(t *testing.T) {
	reg := prometheus.NewRegistry()
	NewMetrics(reg)
	var want strings.Builder
	want.WriteString(`# HELP external_http_requests_total Actual HTTP attempts by bounded provider and outcome.
# TYPE external_http_requests_total counter
`)
	for _, provider := range []string{"pandascore", "oddspapi", "apify", "opendota", "telegram", "hltv", "other"} {
		for _, result := range []string{"response", "transport_error", "client_error", "server_error", "rate_limited"} {
			fmt.Fprintf(&want, "external_http_requests_total{provider=%q,result=%q} 0\n", provider, result)
		}
	}
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want.String()), "external_http_requests_total"); err != nil {
		t.Fatal(err)
	}
}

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
	for _, op := range []string{"SELECT", "INSERT", "UPDATE", "DELETE", "BEGIN", "COMMIT", "ROLLBACK", "COPY", "WITH"} {
		if sqlOperation("\u2003"+strings.ToLower(op)+"\t fixture") != op || sqlOperation(op+"_other") != "OTHER" {
			t.Fatal("incorrect SQL label", op)
		}
	}
	longSQL := "  select " + strings.Repeat("field,", 4096) + " field from sample"
	if n := testing.AllocsPerRun(100, func() {
		if sqlOperation(longSQL) != "SELECT" {
			t.Fatal("select classification")
		}
	}); n != 0 {
		t.Fatalf("SQL label allocated %v times", n)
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

func BenchmarkSQLLabel(b *testing.B) {
	for _, n := range []int{1, 32, 512} {
		sql := " WITH fixture AS (SELECT value FROM items WHERE active) SELECT * FROM fixture" + strings.Repeat(" UNION ALL SELECT * FROM fixture", n)
		b.Run(fmt.Sprintf("bytes_%d", len(sql)), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if sqlOperation(sql) != "WITH" {
					b.Fatal("unexpected label")
				}
			}
		})
	}
}
