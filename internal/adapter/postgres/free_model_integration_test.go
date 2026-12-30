//go:build integration

package postgres_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"cybersport-predictor/internal/adapter/openrouter"
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/aipredictor"
)

func TestSharedFreeModelCheck(t *testing.T) {
	pool, ctx := newTestPool(t)
	var catalogs, keys atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			price := 0
			if catalogs.Add(1) > 1 {
				price = 1
			}
			_, _ = fmt.Fprintf(w, `{"data":[{"id":%q,"pricing":{"prompt":"%d","completion":"0"}}]}`, aipredictor.Model, price)
		case "/key":
			_, _ = fmt.Fprintf(w, `{"data":{"is_free_tier":true,"free_model_daily_requests":{"used":%d,"limit":50,"remaining":49}}}`, keys.Add(1))
		default:
			t.Error("unexpected inference")
		}
	}))
	defer server.Close()
	fresh := func() *openrouter.Client {
		return &openrouter.Client{HTTP: server.Client(), BaseURL: server.URL, Budget: pg.NewOddsRepository(pool)}
	}
	for i := 1; i <= 2; i++ {
		c := fresh()
		if err := c.Prepare(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := c.FreeRemaining(ctx); err != nil || n != 50-i {
			t.Fatal(n, err)
		}
	}
	if catalogs.Load() != 1 || keys.Load() != 2 {
		t.Fatal("unexpected preflight counts")
	}
	if _, err := pool.Exec(ctx, `UPDATE free_model_check SET checked_at=now()-interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := fresh().Prepare(ctx); err == nil {
			t.Fatal("accepted paid price")
		}
	}
	if catalogs.Load() != 2 {
		t.Fatal("expiry or cooldown ignored")
	}
}
