//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/platform/common"
)

func TestMenuSetupSurvivesRestarts(t *testing.T) {
	pool, ctx := newTestPool(t)
	var calls, buttons atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if strings.HasSuffix(r.URL.Path, "/setChatMenuButton") {
			buttons.Add(1)
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()
	run := func(token, url string, want, buttonCount int32) {
		t.Helper()
		client := telegram.NewClient(telegram.Config{Token: token, BaseURL: server.URL}, server.Client())
		client.SyncMenu(ctx, pg.NewTelegramMedia(pool), url, 5*time.Second, slog.Default())
		if calls.Load() != want || buttons.Load() != buttonCount {
			t.Fatalf("calls=%d buttons=%d", calls.Load(), buttons.Load())
		}
	}
	run("101:first", "", 13, 1)
	run("101:rotated", "", 13, 1)
	run("101:rotated", "https://example.test/", 14, 2)
	run("102:other", "", 27, 3)
	if _, err := pool.Exec(ctx, "UPDATE telegram_menu_sync SET expires_at=now() WHERE bot_id=101 AND slot='default:ru'"); err != nil {
		t.Fatal(err)
	}
	run("101:first", "https://example.test/", 28, 3)
	run("101:first", "", 29, 4)
}

func TestMenuSetupOwnershipAndCooldown(t *testing.T) {
	pool, ctx := newTestPool(t)
	store := pg.NewTelegramMedia(pool)
	var old context.Context
	noop := func(context.Context, map[string]string) error { return nil }
	err := store.WithMenuState(ctx, 1, func(owner context.Context, _ map[string]string) error {
		old = context.WithoutCancel(owner)
		if store.WithMenuState(ctx, 1, noop) == nil {
			return errors.New("two owners")
		}
		return store.RecordMenu(owner, 1, "cooldown", "", time.Now().Add(time.Hour))
	})
	if err != nil {
		t.Fatal(err)
	}
	if store.RecordMenu(old, 1, "cooldown", "", time.Now()) == nil {
		t.Fatal("stale writer")
	}
	if _, ok := errors.AsType[*common.DeferredError](store.WithMenuState(ctx, 1, noop)); !ok {
		t.Fatal("lost cooldown")
	}
	if err := store.WithMenuState(ctx, 2, noop); err != nil {
		t.Fatal("cooldown crossed bot boundary")
	}
}
