//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type unavailableHolidayOutbox struct{ common.Outbox }

func (unavailableHolidayOutbox) Enqueue(context.Context, string, string, string, string) (uuid.UUID, error) {
	return uuid.Nil, errors.New("test queue unavailable")
}

func TestHolidayClaimAndQueueCommitTogetherAndSurviveRestart(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	id := common.ChatID{Value: -41}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU, Timezone: "Europe/Moscow"}); err != nil {
		t.Fatal(err)
	}
	scheduler := func(year int, outbox common.Outbox) *app.HolidayScheduler {
		return &app.HolidayScheduler{
			Chats: chats, Store: pg.NewScheduledReportRepository(pool), Switches: chats, Outbox: outbox,
			Lock: pg.NewClusterLock(pool), Clock: common.FixedClock(time.Date(year, 1, 1, 7, 0, 0, 0, time.UTC)), Log: slog.Default(),
			RunTx: func(ctx context.Context, fn func(context.Context) error) error { return pg.RunInTx(ctx, pool, fn) },
		}
	}
	assertCounts := func(want int) {
		t.Helper()
		var claims, queued int
		err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM scheduled_report WHERE report_type='HOLIDAY'),
			(SELECT count(*) FROM outbox_event WHERE event_type=$1)`, common.HolidayGreetingEvent).Scan(&claims, &queued)
		if err != nil || claims != want || queued != want {
			t.Fatalf("claims=%d queued=%d want=%d: %v", claims, queued, want, err)
		}
	}
	scheduler(2027, pg.NewOutbox(pool)).Dispatch(ctx)
	assertCounts(0)
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatHolidayNewYear), true); err != nil {
		t.Fatal(err)
	}
	scheduler(2027, unavailableHolidayOutbox{}).Dispatch(ctx)
	assertCounts(0)
	for range 2 {
		scheduler(2027, pg.NewOutbox(pool)).Dispatch(ctx)
	}
	assertCounts(1)
	scheduler(2028, pg.NewOutbox(pool)).Dispatch(ctx)
	assertCounts(2)
}

func TestStaticMediaMigrationKeepsOtherPreferencesAndExplicitChoices(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	for i, mode := range []string{"ANIMATION", "PHOTO", "NONE"} {
		id := common.ChatID{Value: int64(i + 1)}
		if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true}); err != nil {
			t.Fatal(err)
		}
		if err := chats.SetPollMediaMode(ctx, id, mode); err != nil {
			t.Fatal(err)
		}
		for _, scope := range []common.NotifyScope{common.ScopeChat, common.ScopeUser, common.ScopeOperator} {
			if err := chats.SetNotifyEnabled(ctx, scope, id.Value, string(common.ChatWidgetMotion), true); err != nil {
				t.Fatal(err)
			}
		}
	}
	raw, err := os.ReadFile("migrations/0149_static_media_defaults.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, _ := strings.Cut(string(raw), "-- +goose Down")
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"PHOTO", "PHOTO", "NONE"} {
		id := common.ChatID{Value: int64(i + 1)}
		got, err := chats.PollMediaMode(ctx, id)
		if err != nil || got != want {
			t.Fatalf("media=%s want=%s: %v", got, want, err)
		}
		for _, scope := range []common.NotifyScope{common.ScopeChat, common.ScopeUser, common.ScopeOperator} {
			on, err := chats.NotifyEnabled(ctx, scope, id.Value, string(common.ChatWidgetMotion))
			if err != nil || on != (scope != common.ScopeChat) {
				t.Fatalf("scope=%s on=%v: %v", scope, on, err)
			}
		}
		for _, holiday := range []common.ChatNotificationKind{common.ChatHolidayNewYear, common.ChatHolidayChristmas, common.ChatHolidayVictoryDay} {
			if on, err := chats.NotifyEnabled(ctx, common.ScopeChat, id.Value, string(holiday)); err != nil || on {
				t.Fatalf("holiday enabled without opt-in: %v", err)
			}
		}
	}
	// The downgrade must not undo a later administrator choice.
	if err := chats.SetPollMediaMode(ctx, common.ChatID{Value: 1}, "ANIMATION"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	if mode, err := chats.PollMediaMode(ctx, common.ChatID{Value: 1}); err != nil || mode != "ANIMATION" {
		t.Fatalf("downgrade overwrote explicit choice: %s, %v", mode, err)
	}
}
