package app

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"  // register the decoder
	_ "image/jpeg" // register the decoder
	"image/png"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register the decoder
)

// crestEmojiSize is the side of the square Telegram wants for a custom
// emoji picture, and crestEmojiMaxBytes the most it accepts of one.
const (
	crestEmojiSize     = 100
	crestEmojiMaxBytes = 64 * 1024
)

var errCrestNotRenderable = errors.New("crest cannot be rendered as an emoji")

// renderCrestEmoji fits a mirrored crest into a transparent 100×100 PNG,
// keeping its proportions. Formats the decoders above don't know — an SVG,
// chiefly — return errCrestNotRenderable: the caller records that and moves
// on, because retrying a picture that cannot be read never ends differently.
func renderCrestEmoji(src []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, errCrestNotRenderable
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, errCrestNotRenderable
	}

	scale := float64(crestEmojiSize) / float64(max(w, h))
	dw, dh := max(1, int(float64(w)*scale+0.5)), max(1, int(float64(h)*scale+0.5))
	dst := image.NewNRGBA(image.Rect(0, 0, crestEmojiSize, crestEmojiSize))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.NRGBA{}}, image.Point{}, draw.Src)
	x, y := (crestEmojiSize-dw)/2, (crestEmojiSize-dh)/2
	xdraw.CatmullRom.Scale(dst, image.Rect(x, y, x+dw, y+dh), img, bounds, xdraw.Over, nil)

	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, dst); err != nil {
		return nil, err
	}
	if out.Len() > crestEmojiMaxBytes {
		return nil, errCrestNotRenderable
	}
	return out.Bytes(), nil
}
