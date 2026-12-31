//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"cybersport-predictor/internal/app"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

func TestDatabaseFailureAttribution(t *testing.T) {
	reg := prometheus.NewRegistry()
	metrics := app.NewMetrics(reg)
	cfg, err := pgxpool.ParseConfig(sharedDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = app.NewDatabaseTracer(reg)
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	metrics.ObserveJob(t.Context(), "database-state", func(ctx context.Context) {
		work, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if err := pool.Ping(work); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline, got %v", err)
		}
	})
	conn.Release()
	canceled, cancel := context.WithCancel(app.WithDatabaseRoute(t.Context(), "telegram_webhook"))
	cancel()
	if err := pool.Ping(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if _, err := pool.Exec(app.WithDatabaseRoute(t.Context(), "miniapp_private_fixture"), "SELECT 1/0 AS private_sql_fixture"); err == nil {
		t.Fatal("expected query error")
	}
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	if pool.Stat().CanceledAcquireCount() != 2 {
		t.Fatal("unexpected pool cancellation count")
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]bool{"database-state/acquire/deadline/full": true, "telegram_webhook/before_acquire/canceled/unchecked": true, "miniapp/query/error/unchecked": true}
	for _, f := range families {
		if f.GetName() != "database_failures_total" {
			continue
		}
		for _, m := range f.Metric {
			labels := map[string]string{}
			for _, l := range m.Label {
				labels[l.GetName()] = l.GetValue()
			}
			key := labels["workload"] + "/" + labels["stage"] + "/" + labels["cause"] + "/" + labels["pool"]
			if !expected[key] || len(labels) != 4 || m.GetCounter().GetValue() != 1 {
				t.Fatal("unexpected failure metric")
			}
			delete(expected, key)
		}
	}
	if len(expected) != 0 {
		t.Fatal("missing failure metrics", expected)
	}
}
