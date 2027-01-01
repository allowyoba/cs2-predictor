package matchcard

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestRemoteCardsMatchLocal(t *testing.T) {
	var count atomic.Int32
	h := RenderHandler("a")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	client := NewRemoteRenderer(server.URL, "a", nil)
	local := NewRenderer()
	logo := func(c color.Color) Logo {
		im := image.NewRGBA(image.Rect(0, 0, 1, 1))
		im.Set(0, 0, c)
		var b bytes.Buffer
		if err := png.Encode(&b, im); err != nil {
			t.Fatal(err)
		}
		return DecodeLogo(b.Bytes(), nil)
	}
	s := Scene{Kind: "match", First: "Первый", Second: "B", FirstLogo: logo(color.White)}
	cases := []Scene{s, s, {Kind: "player", Entries: []Entry{{Name: "A", Points: 5}}}, {Kind: "player", Entries: []Entry{{Name: "B", Points: 5}}}}
	cases[1].FirstLogo = logo(color.Black)
	for i, scene := range cases {
		motion := i == 0
		want, err := local.Render(t.Context(), scene, motion)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			got, err := client.Render(t.Context(), scene, motion)
			if err != nil || !bytes.Equal(got.Data, want.Data) || got.MIME != want.MIME {
				t.Fatalf("render %d mismatch: %v", i, err)
			}
		}
	}
	if count.Load() != int32(len(cases)) {
		t.Fatal("cache collision or repeated request")
	}
}

func TestRemoteRevisionAndFailure(t *testing.T) {
	server := httptest.NewServer(RenderHandler("new"))
	client := NewRemoteRenderer(server.URL, "old", nil)
	s := Scene{Kind: "match", First: "A"}
	if _, err := client.Render(t.Context(), s, true); err == nil {
		t.Fatal("accepted different renderer revision")
	}
	server.Close()
	media, err := client.Render(t.Context(), s, false)
	if err != nil || media.MIME != "image/png" {
		t.Fatal("missing local fallback")
	}
}

type countingStore struct{ calls atomic.Int32 }

func (s *countingStore) LoadOrRender(_ context.Context, _ string, render func() (Media, error)) (Media, error) {
	s.calls.Add(1)
	return render()
}

func TestEncoderQueueDoesNotOpenCacheTransactions(t *testing.T) {
	r := NewRenderer()
	store := &countingStore{}
	r.Store = store
	r.gate <- struct{}{}
	r.gate <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := r.Render(ctx, Scene{Kind: "match"}, true); err == nil || store.calls.Load() != 0 {
		t.Fatal("queued animation reached the store")
	}
}
