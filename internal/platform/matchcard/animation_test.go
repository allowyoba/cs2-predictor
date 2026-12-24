package matchcard

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"testing"
)

func TestPaletteSkipsOnlyUnlitBackground(t *testing.T) {
	base := image.NewRGBA(image.Rect(0, 0, 1000, 500))
	draw.Draw(base, base.Bounds(), image.NewUniform(background), image.Point{}, draw.Src)
	base.SetRGBA(3, 5, foreground)
	mask := image.NewAlpha(base.Bounds())
	mask.SetAlpha(998, 499, color.Alpha{A: 1})
	sample, highlights := paletteSample(base, mask)
	if len(highlights) != 1 || highlights[0] != image.Pt(998, 499) {
		t.Fatalf("lost masked background pixel: %v", highlights)
	}
	if len(sample.Pix) > 4*13 {
		t.Fatalf("sparse scene used %d sample bytes", len(sample.Pix))
	}
	colors := make(map[color.RGBA]int)
	for x := range sample.Rect.Dx() {
		colors[sample.RGBAAt(x, 0)]++
	}
	if colors[background] != 2 || colors[foreground] != 6 || colors[lighten(background, .25)] != 1 {
		t.Fatal("incorrect shade weights")
	}
}

func TestAnimationWithNoVisibleArtwork(t *testing.T) {
	base := image.NewRGBA(image.Rect(0, 0, 14, 8))
	draw.Draw(base, base.Bounds(), image.NewUniform(background), image.Point{}, draw.Src)
	mask := image.NewAlpha(base.Bounds())
	media, err := encodeAnimation(t.Context(), base, mask)
	if err != nil {
		t.Fatal(err)
	}
	anim, err := gif.DecodeAll(bytes.NewReader(media.Data))
	if err != nil {
		t.Fatal(err)
	}
	if len(anim.Image) != 30 || color.RGBAModel.Convert(anim.Image[0].At(0, 0)) != background {
		t.Fatal("empty artwork did not retain its background")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := encodeAnimation(ctx, base, mask); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}

func BenchmarkCardAnimation(b *testing.B) {
	for _, scene := range []Scene{
		{Kind: "match", Header: "Турнир · CS2", First: "Север", Second: "東京", Footer: "24.12 · 21:00", Detail: "BO3 · UTC+03:00"},
		{Kind: "ranking", Header: "Standings", Entries: []Entry{{Name: "A", Rank: 1}, {Name: "B", Rank: 2}, {Name: "C", Rank: 3}}},
		{Kind: "award", Header: "Турнир", First: "Игрок", Footer: "Игрок года", Year: 2026},
	} {
		b.Run(scene.Kind, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := encodeScene(b.Context(), scene, true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
