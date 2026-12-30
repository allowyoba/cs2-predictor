//go:build integration

package postgres_test

import (
	"testing"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func TestConcurrentChatSettingsCreationPreservesBothChanges(t *testing.T) {
	pool, ctx := newTestPool(t)
	repository := pg.NewChatRepository(pool)
	defaults := chat.Settings{ChatID: common.ChatID{Value: -87242}, Locale: common.LocaleRU, Timezone: "UTC"}
	errs := make(chan error, 2)
	start := make(chan struct{})
	for _, change := range []func(*chat.Settings) bool{
		func(s *chat.Settings) bool { s.Timezone = "Europe/Moscow"; return true },
		func(s *chat.Settings) bool { s.ResultPlainText = true; return true },
	} {
		go func() {
			<-start
			_, err := chat.ChangeSettings(ctx, repository, defaults, change)
			errs <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	settings, err := repository.Find(ctx, defaults.ChatID)
	if err != nil || settings == nil || settings.Timezone != "Europe/Moscow" || !settings.ResultPlainText {
		t.Fatalf("concurrent settings write lost a field: %+v, %v", settings, err)
	}
}

func TestResultListVisibilityDefaultsAndPersists(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewChatRepository(pool)
	defaults := chat.Settings{ChatID: common.ChatID{Value: -87243}, Locale: common.LocaleRU, Timezone: "UTC", Active: true}
	if _, err := repo.Save(ctx, defaults); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []chat.ResultListVisibility{chat.ResultListsOpen, chat.ResultListsHidden, chat.ResultListsMajorFinalOpen} {
		if mode != chat.ResultListsOpen {
			if _, err := chat.ChangeSettings(ctx, repo, defaults, func(s *chat.Settings) bool {
				s.ResultListVisibility = mode
				return true
			}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := repo.Find(ctx, defaults.ChatID)
		if err != nil || got == nil || got.ResultListVisibility != mode {
			t.Fatalf("visibility mode %d: %+v, %v", mode, got, err)
		}
	}
}
