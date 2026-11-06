package matchcard

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"
	"sync"

	"codeberg.org/go-fonts/dejavu/dejavusansbold"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

var cardFont = sync.OnceValues(func() (*opentype.Font, error) { return opentype.Parse(dejavusansbold.TTF) })

// Render uses local assets only; publishing a poll never waits for a logo provider.
func Render(event, first, second, format string) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, 1000, 440))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: color.RGBA{R: 18, G: 25, B: 43, A: 255}}, image.Point{}, draw.Src)
	parsed, err := cardFont()
	if err != nil {
		return nil, err
	}
	line := func(text string, y int, size float64) error {
		face, err := opentype.NewFace(parsed, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
		if err != nil {
			return err
		}
		defer func() { _ = face.Close() }()
		text = strings.Join(strings.Fields(text), " ")
		if runes := []rune(text); len(runes) > 200 {
			text = string(runes[:199]) + "…"
		}
		for font.MeasureString(face, text).Ceil() > 900 {
			r := []rune(text)
			if len(r) < 2 {
				break
			}
			text = string(r[:len(r)-2]) + "…"
		}
		d := font.Drawer{Dst: img, Src: image.NewUniform(color.RGBA{R: 232, G: 239, B: 255, A: 255}), Face: face, Dot: fixed.P(50, y)}
		d.DrawString(text)
		return nil
	}
	for _, l := range []struct {
		text string
		y    int
		size float64
	}{{event, 65, 25}, {first, 170, 43}, {"VS · " + format, 240, 24}, {second, 325, 43}} {
		if err := line(l.text, l.y, l.size); err != nil {
			return nil, err
		}
	}
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}
