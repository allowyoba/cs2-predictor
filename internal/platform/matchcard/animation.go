package matchcard

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"math"

	"github.com/soniakeys/quant"
	"github.com/soniakeys/quant/median"
)

func encodeAnimation(ctx context.Context, first *image.RGBA, mask *image.Alpha) (Media, error) {
	if err := ctx.Err(); err != nil {
		return Media{}, err
	}
	sample, highlights := paletteSample(first, mask)
	quantized := median.Quantizer(240).Palette(sample)
	colors := quantized.ColorPalette()
	indexes := make(map[color.RGBA]uint8)
	for _, ink := range []color.RGBA{background, foreground, muted, green, gold} {
		index := len(colors)
		if index < 0 || index > 255 {
			return Media{}, fmt.Errorf("GIF palette exceeds 256 colors")
		}
		indexes[ink] = uint8(index)
		colors = append(colors, ink)
	}
	anim := &gif.GIF{LoopCount: -1, Config: image.Config{ColorModel: colors, Width: first.Bounds().Dx(), Height: first.Bounds().Dy()}}
	current := image.NewPaletted(first.Bounds(), colors)
	palette := gifPalette{quantized, indexes}
	for y := 0; y < current.Rect.Dy(); y++ {
		for x := 0; x < current.Rect.Dx(); x++ {
			index, err := palette.index(first.RGBAAt(x, y))
			if err != nil {
				return Media{}, err
			}
			current.SetColorIndex(x, y, index)
		}
	}
	// Video transcoders may discard the final GIF frame's extra delay.
	const frames, delay = 30, 10
	for i := range frames {
		if err := ctx.Err(); err != nil {
			return Media{}, err
		}
		rect := current.Rect
		if i > 0 {
			progress := float64(i) / (frames - 1)
			changed, err := palette.shine(current, first, highlights, progress)
			if err != nil {
				return Media{}, err
			}
			rect = changed
		}
		anim.Image = append(anim.Image, copyFrame(current, rect))
		anim.Disposal = append(anim.Disposal, gif.DisposalNone)
		anim.Delay = append(anim.Delay, delay)
	}
	var data bytes.Buffer
	if err := gif.EncodeAll(&data, anim); err != nil {
		return Media{}, err
	}
	if data.Len() > 8<<20 {
		return Media{}, fmt.Errorf("card animation exceeds size limit")
	}
	return Media{data.Bytes(), "image/gif", "card.gif"}, nil
}

type gifPalette struct {
	colors  quant.Palette
	indexes map[color.RGBA]uint8
}

func (p gifPalette) index(c color.RGBA) (uint8, error) {
	if value, ok := p.indexes[c]; ok {
		return value, nil
	}
	nearest := p.colors.IndexNear(c)
	if nearest < 0 || nearest > 255 {
		return 0, fmt.Errorf("invalid GIF palette index")
	}
	index := uint8(nearest)
	p.indexes[c] = index
	return index, nil
}

// Always start from the original ink, so the highlight never accumulates.
func (p gifPalette) shine(current *image.Paletted, base *image.RGBA, highlights []image.Point, progress float64) (image.Rectangle, error) {
	var changed image.Rectangle
	phase := -0.3 + 1.8*progress
	width, height := current.Rect.Dx(), current.Rect.Dy()
	for _, point := range highlights {
		x, y := point.X, point.Y
		distance := float64(x)/float64(width) + float64(y)/float64(height)*.2 - phase
		mix := .25 * math.Exp(-(distance/.065)*(distance/.065))
		index, err := p.index(lighten(base.RGBAAt(x, y), mix))
		if err != nil {
			return image.Rectangle{}, err
		}
		if current.ColorIndexAt(x, y) != index {
			current.SetColorIndex(x, y, index)
			changed = changed.Union(image.Rect(x, y, x+1, y+1))
		}
	}
	if changed.Empty() {
		return image.Rect(0, 0, 1, 1), nil
	}
	return changed, nil
}

// A SubImage would retain the whole canvas and change on the next pass.
func copyFrame(current *image.Paletted, rect image.Rectangle) *image.Paletted {
	frame := image.NewPaletted(rect, current.Palette)
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		start := current.PixOffset(rect.Min.X, y)
		copy(frame.Pix[frame.PixOffset(rect.Min.X, y):], current.Pix[start:start+rect.Dx()])
	}
	return frame
}

func lighten(c color.RGBA, mix float64) color.RGBA {
	c.R += uint8(float64(255-c.R) * mix)
	c.G += uint8(float64(255-c.G) * mix)
	c.B += uint8(float64(255-c.B) * mix)
	return c
}

// The background has an exact palette slot. Keep one sample of it and
// preserve the relative weights of the other colors across the six shades.
func paletteSample(base *image.RGBA, mask *image.Alpha) (*image.RGBA, []image.Point) {
	const levels = 6
	bounds := base.Bounds()
	pixels, lit := 0, 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if mask.AlphaAt(x, y).A != 0 {
				lit++
			} else if base.RGBAAt(x, y) == background {
				continue
			}
			pixels++
		}
	}
	sample := image.NewRGBA(image.Rect(0, 0, 1+pixels*levels, 1))
	sample.SetRGBA(0, 0, background)
	highlights := make([]image.Point, 0, lit)
	i := 1
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := base.RGBAAt(x, y)
			animated := mask.AlphaAt(x, y).A != 0
			if animated {
				highlights = append(highlights, image.Pt(x, y))
			} else if c == background {
				continue
			}
			for level := range levels {
				shade := c
				if animated {
					shade = lighten(c, float64(level)*.05)
				}
				sample.SetRGBA(i, 0, shade)
				i++
			}
		}
	}
	return sample, highlights
}
