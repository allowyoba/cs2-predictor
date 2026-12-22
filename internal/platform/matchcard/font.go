package matchcard

import (
	_ "embed"
	"image"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/text/unicode/norm"
)

//go:embed assets/NotoSansCJKsc-Bold.otf
var cjkFontData []byte

var cjkFont = sync.OnceValues(func() (*opentype.Font, error) { return opentype.Parse(cjkFontData) })

// Measure, wrap and draw with the same per-rune face.
type labelFace struct {
	font.Face
	primary  *opentype.Font
	options  opentype.FaceOptions
	fallback font.Face
}

func (f *labelFace) faceFor(r rune) font.Face {
	if id, err := f.primary.GlyphIndex(nil, r); err == nil && id != 0 {
		return f.Face
	}
	if f.fallback == nil {
		if parsed, err := cjkFont(); err == nil {
			f.fallback, _ = opentype.NewFace(parsed, &f.options)
		}
	}
	if f.fallback != nil {
		return f.fallback
	}
	return f.Face
}
func (f *labelFace) Glyph(dot fixed.Point26_6, r rune) (image.Rectangle, image.Image, image.Point, fixed.Int26_6, bool) {
	return f.faceFor(r).Glyph(dot, r)
}
func (f *labelFace) GlyphAdvance(r rune) (fixed.Int26_6, bool) {
	return f.faceFor(r).GlyphAdvance(r)
}
func (f *labelFace) GlyphBounds(r rune) (fixed.Rectangle26_6, fixed.Int26_6, bool) {
	return f.faceFor(r).GlyphBounds(r)
}
func (f *labelFace) Kern(a, b rune) fixed.Int26_6 {
	face := f.faceFor(a)
	if face != f.faceFor(b) {
		return 0
	}
	return face.Kern(a, b)
}
func (f *labelFace) Close() error {
	if f.fallback != nil {
		_ = f.fallback.Close()
	}
	return f.Face.Close()
}

func readableLabel(face font.Face, value string) string {
	value = norm.NFKC.String(value)
	value = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.In(r, unicode.Cf, unicode.Variation_Selector):
			return -1
		}
		if _, ok := face.GlyphAdvance(r); !ok {
			return ' '
		}
		return r
	}, value)
	return strings.Join(strings.Fields(value), " ")
}
