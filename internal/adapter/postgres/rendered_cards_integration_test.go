//go:build integration

package postgres_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/platform/matchcard"
)

func TestRenderedCardsEncodeOnceAcrossReadersAndRestarts(t *testing.T) {
	pool, ctx := newTestPool(t)
	var renders atomic.Int32
	render := func() (matchcard.Media, error) {
		renders.Add(1)
		return matchcard.Media{Data: []byte("GIF89a-shared"), MIME: "image/gif", Filename: "card.gif"}, nil
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			media, err := pg.NewRenderedCards(pool).LoadOrRender(ctx, "same-match-variant", render)
			if err != nil || string(media.Data) != "GIF89a-shared" {
				t.Errorf("shared artwork: %q %v", media.Data, err)
			}
		})
	}
	wg.Wait()
	if _, err := pg.NewRenderedCards(pool).LoadOrRender(ctx, "same-match-variant", render); err != nil {
		t.Fatal(err)
	}
	const key = "same-match-variant"
	for _, fixture := range []struct {
		stamp time.Duration
		touch bool
	}{{-5 * time.Minute, false}, {-2 * time.Hour, true}} {
		initial := time.Now().Add(fixture.stamp).UTC().Truncate(time.Microsecond)
		if _, err := pool.Exec(ctx, "UPDATE rendered_card SET last_used_at=$1 WHERE cache_key=$2", initial, key); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.NewRenderedCards(pool).LoadOrRender(ctx, key, render); err != nil {
			t.Fatal(err)
		}
		var current time.Time
		if err := pool.QueryRow(ctx, "SELECT last_used_at FROM rendered_card WHERE cache_key=$1", key).Scan(&current); err != nil {
			t.Fatal(err)
		}
		if current.After(initial) != fixture.touch {
			t.Fatalf("last use time for age %s = %v, initial %v", fixture.stamp, current, initial)
		}
	}

	if renders.Load() != 1 {
		t.Fatalf("encoded %d times", renders.Load())
	}
}
