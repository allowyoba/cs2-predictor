package matchcard

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/png"
	"strings"
	"testing"
	"time"
)

func TestScenesRenderStaticAndAnimatedWithStableEndpoints(t *testing.T) {
	old := 3
	for _, kind := range []string{"match", "result", "ranking", "player", "scores", "schedule", "milestone", "record", "finalists", "ballot", "award"} {
		t.Run(kind, func(t *testing.T) {
			scene := Scene{Kind: kind, Scores: []ScoreRow{{First: "A", Second: "B", Score: "1:1", Corrected: true}}, Header: "Турнир · CS2", First: strings.Repeat("Длинное имя ", 8), Second: "BetBoom Team", Score: "2 : 1", Winner: 1, Year: 2026, Footer: "Игрок года", Detail: "Пример", Entries: []Entry{{Name: "Алексей", Rank: 1, Previous: &old, Points: 127, Predictions: 10, Correct: 6}}}
			r := NewRenderer()
			still, err := r.Render(context.Background(), scene, false)
			if err != nil {
				t.Fatal(err)
			}
			config, err := png.DecodeConfig(bytes.NewReader(still.Data))
			if err != nil || config.Width != 1000 {
				t.Fatalf("PNG %v %v", config, err)
			}
			motion, err := r.Render(context.Background(), scene, true)
			if err != nil {
				t.Fatal(err)
			}
			animation, err := gif.DecodeAll(bytes.NewReader(motion.Data))
			if err != nil || len(animation.Image) != 30 || animation.LoopCount != -1 {
				t.Fatalf("animation %v %v", animation, err)
			}
			if animation.Config.Width != 1000 {
				t.Fatalf("GIF downscaled to %d", animation.Config.Width)
			}
			duration := 0
			for _, delay := range animation.Delay {
				if delay != 10 {
					t.Fatal("uneven frame delay may be dropped by video transcoders")
				}
				duration += delay
			}
			if animation.Config.Width != config.Width || animation.Config.Height != config.Height || duration != 300 {
				t.Fatal("unstable animation dimensions or duration")
			}
		})
	}
}
func TestShimmerIsConfinedToNonTransparentLogo(t *testing.T) {
	mark := image.NewRGBA(image.Rect(0, 0, 40, 40))
	mark.Set(20, 20, color.RGBA{R: 255, A: 255})
	scene := Scene{Kind: "match", First: "A", Second: "B", FirstLogo: Logo{Image: mark}}
	base, mask, err := paintScene(scene)
	if err != nil {
		t.Fatal(err)
	}
	checkTeamHighlights(t, base, mask)
	// The corner of the logo rectangle must keep the card background.
	if base.RGBAAt(180, 94) != background {
		t.Fatal("logo acquired an opaque backing")
	}
}

func TestMissingMarksAnimateOnlyTheFramesAroundInitials(t *testing.T) {
	empty := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for _, kind := range []string{"match", "result"} {
		t.Run(kind, func(t *testing.T) {
			scene := Scene{Kind: kind, First: "Арктика", Second: "東京", Score: "1 : 1", Series: "BO2"}
			base, mask, err := paintScene(scene)
			if err != nil {
				t.Fatal(err)
			}
			scene.SecondLogo = Logo{Image: empty}
			transparent, _, err := paintScene(scene)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(transparent.Pix, base.Pix) {
				t.Fatal("transparent logo suppressed the fallback")
			}
			for y := range mask.Rect.Dy() {
				for x := range mask.Rect.Dx() {
					if mask.AlphaAt(x, y).A == 0 {
						continue
					}
					center := 250 + (x/500)*500
					pt := image.Pt(x, y)
					if !pt.In(image.Rect(center-80, 94, center+80, 234)) || pt.In(image.Rect(center-59, 120, center+59, 185)) {
						t.Fatalf("animated text or background at %v", pt)
					}
				}
			}
			checkTeamHighlights(t, base, mask)
		})
	}
}

func checkTeamHighlights(t *testing.T, base *image.RGBA, mask *image.Alpha) {
	t.Helper()
	media, err := encodeAnimation(t.Context(), base, mask)
	if err != nil {
		t.Fatal(err)
	}
	anim, err := gif.DecodeAll(bytes.NewReader(media.Data))
	if err != nil {
		t.Fatal(err)
	}
	first := anim.Image[0]
	canvas := image.NewRGBA(base.Bounds())
	moved := [2]bool{}
	for i, frame := range anim.Image {
		draw.Draw(canvas, frame.Bounds(), frame, frame.Rect.Min, draw.Src)
		for y := frame.Rect.Min.Y; y < frame.Rect.Max.Y; y++ {
			for x := frame.Rect.Min.X; x < frame.Rect.Max.X; x++ {
				if canvas.RGBAAt(x, y) == color.RGBAModel.Convert(first.At(x, y)) {
					continue
				}
				moved[x/500] = true
				if mask.AlphaAt(x, y).A == 0 {
					t.Fatalf("changed outside logo in frame %d at %d,%d", i, x, y)
				}
			}
		}
	}
	if !moved[0] || !moved[1] {
		t.Fatalf("missing team highlight, got %v", moved)
	}
	for y := 0; y < base.Rect.Dy(); y++ {
		for x := 0; x < base.Rect.Dx(); x++ {
			if canvas.RGBAAt(x, y) != color.RGBAModel.Convert(first.At(x, y)) {
				t.Fatalf("highlight stuck at %d,%d", x, y)
			}
		}
	}
}

func TestRendererCancellationAndYearCacheIsolation(t *testing.T) {
	r := NewRenderer()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Render(ctx, Scene{Kind: "award"}, true); err == nil {
		t.Fatal("cancelled render continued")
	}
	a, err := r.Render(context.Background(), Scene{Kind: "award", Year: 2025}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Render(context.Background(), Scene{Kind: "award", Year: 2026}, false)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a.Data, b.Data) {
		t.Fatal("cached year leaked into another award")
	}
}

func TestResultCardOmitsFooterAndGIFKeepsExactTextColors(t *testing.T) {
	scene := Scene{Kind: "result", Header: "Event", First: "A", Second: "B", Score: "2 : 1", Footer: "Матч завершён", Detail: "BO3"}
	base, _, err := paintScene(scene)
	if err != nil {
		t.Fatal(err)
	}
	if base.Bounds().Dy() != 360 {
		t.Fatalf("result still has footer space: %v", base.Bounds())
	}
	media, err := NewRenderer().Render(context.Background(), scene, true)
	if err != nil {
		t.Fatal(err)
	}
	animation, err := gif.DecodeAll(bytes.NewReader(media.Data))
	if err != nil {
		t.Fatal(err)
	}
	checked := false
	for y := 0; y < base.Bounds().Dy(); y++ {
		for x := 0; x < base.Bounds().Dx(); x++ {
			if base.RGBAAt(x, y) == foreground {
				checked = true
				if color.RGBAModel.Convert(animation.Image[0].At(x, y)) != foreground {
					t.Fatalf("text color altered at %d,%d", x, y)
				}
			}
		}
	}
	if !checked {
		t.Fatal("test did not cover foreground text")
	}
	for _, frame := range animation.Image {
		if !frame.Bounds().In(base.Bounds()) {
			t.Fatalf("delta frame out of bounds: %v", frame.Bounds())
		}
	}
}

func TestCachedRenderDoesNotWaitForEncoder(t *testing.T) {
	r := NewRenderer()
	scene := Scene{Kind: "match", First: "A", Second: "B"}
	want, err := r.Render(context.Background(), scene, false)
	if err != nil {
		t.Fatal(err)
	}
	r.gate <- struct{}{}
	r.gate <- struct{}{}
	defer func() { <-r.gate; <-r.gate }()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	got, err := r.Render(ctx, scene, false)
	if err != nil || len(got.Data) != len(want.Data) {
		t.Fatalf("cached render blocked: %v", err)
	}
}

func TestRendererEvictsOnlyOldestEntries(t *testing.T) {
	r := NewRenderer()
	for i := range 17 {
		r.remember([32]byte{byte(i)}, Media{Data: []byte{1}})
	}
	if len(r.cache) != 16 || r.retainedBytes != 16 {
		t.Fatalf("cache entries = %d, bytes = %d", len(r.cache), r.retainedBytes)
	}
	if _, ok := r.cache[[32]byte{0}]; ok {
		t.Fatal("oldest entry was retained")
	}
	r.remember([32]byte{10}, Media{Data: []byte{1, 2}})
	if len(r.cache) != 16 || r.retainedBytes != 17 {
		t.Fatalf("replacement evicted another entry: entries = %d, bytes = %d", len(r.cache), r.retainedBytes)
	}
	r.remember([32]byte{17}, Media{Data: make([]byte, 24<<20)})
	if len(r.cache) != 1 || r.retainedBytes != 24<<20 {
		t.Fatalf("byte budget not enforced: entries = %d, bytes = %d", len(r.cache), r.retainedBytes)
	}
	r.remember([32]byte{18}, Media{Data: make([]byte, 24<<20+1)})
	if _, ok := r.cache[[32]byte{17}]; !ok || len(r.cache) != 1 {
		t.Fatal("oversized entry disturbed cache")
	}
}
