//go:build integration

package postgres_test

import (
	"sync"
	"sync/atomic"
	"testing"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/platform/matchcard"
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
	if renders.Load() != 1 {
		t.Fatalf("encoded %d times", renders.Load())
	}
}
