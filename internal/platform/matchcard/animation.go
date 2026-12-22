package matchcard

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"math"

	"github.com/soniakeys/quant"
	"github.com/soniakeys/quant/median"
)

func encodeAnimation(ctx context.Context, first *image.RGBA, mask *image.Alpha) (Media, error) {
	quantized := median.Quantizer(240).Palette(paletteSample(first, mask))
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
			changed, err := palette.shine(current, first, mask, progress)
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
func (p gifPalette) shine(current *image.Paletted, base *image.RGBA, mask *image.Alpha, progress float64) (image.Rectangle, error) {
	var changed image.Rectangle
	phase := -0.3 + 1.8*progress
	width, height := current.Rect.Dx(), current.Rect.Dy()
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			if mask.AlphaAt(x, y).A == 0 {
				continue
			}
			distance := float64(x)/float64(width) + float64(y)/float64(height)*.2 - phase
			mix := .25 * math.Exp(-(distance/.065)*(distance/.065))
			c := base.RGBAAt(x, y)
			c.R += uint8(float64(255-c.R) * mix)
			c.G += uint8(float64(255-c.G) * mix)
			c.B += uint8(float64(255-c.B) * mix)
			index, err := p.index(c)
			if err != nil {
				return image.Rectangle{}, err
			}
			if current.ColorIndexAt(x, y) != index {
				current.SetColorIndex(x, y, index)
				changed = changed.Union(image.Rect(x, y, x+1, y+1))
			}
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

func paletteSample(base *image.RGBA, mask *image.Alpha) *image.RGBA {
	bounds := base.Bounds()
	const levels = 6
	sample := image.NewRGBA(image.Rect(0, 0, bounds.Dx()*levels, bounds.Dy()))
	for level := 0; level < levels; level++ {
		offset := level * bounds.Dx()
		draw.Draw(sample, bounds.Add(image.Pt(offset, 0)), base, image.Point{}, draw.Src)
		strength := float64(level) * .05
		for y := 0; y < bounds.Dy(); y++ {
			for x := 0; x < bounds.Dx(); x++ {
				if mask.AlphaAt(x, y).A == 0 {
					continue
				}
				c := base.RGBAAt(x, y)
				c.R += uint8(float64(255-c.R) * strength)
				c.G += uint8(float64(255-c.G) * strength)
				c.B += uint8(float64(255-c.B) * strength)
				sample.SetRGBA(x+offset, y, c)
			}
		}
	}
	return sample
}
