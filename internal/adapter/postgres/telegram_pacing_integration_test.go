//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
)

func TestTelegramSharedPacing(t *testing.T) {
	pool, ctx := newTestPool(t)
	results := make(chan time.Duration, 3)
	for range 3 {
		go func() {
			delay, err := (pg.TelegramPacing{Pool: pool}).Reserve(ctx, 42, 0, time.Minute, 20)
			if err != nil {
				t.Error(err)
			}
			results <- delay
		}()
	}
	accepted := 0
	for range 3 {
		if <-results == 0 {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted %d concurrent requests", accepted)
	}
	p := pg.TelegramPacing{Pool: pool}
	for i := range 21 {
		delay, err := p.Reserve(ctx, 43, 0, 0, 20)
		if err != nil || (delay == 0) != (i < 20) {
			t.Fatalf("minute %d: %s %v", i, delay, err)
		}
	}
	if err := p.Cooldown(ctx, 0, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := p.Cooldown(ctx, 0, time.Second); err != nil {
		t.Fatal(err)
	}
	delay, err := p.Reserve(ctx, 44, 0, 0, 20)
	if err != nil || delay < time.Minute {
		t.Fatalf("global cooldown %s %v", delay, err)
	}
}
