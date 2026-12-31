package matchcard

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"sync"

	"codeberg.org/go-fonts/dejavu/dejavusanscondensedbold"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

var cardFont = sync.OnceValues(func() (*opentype.Font, error) { return opentype.Parse(dejavusanscondensedbold.TTF) })

type Logo struct {
	source  []byte
	Key     string
	Image   image.Image
	IsLight *bool
}
type painter struct {
	image *image.RGBA
	face  *opentype.Font
}

func Render(event, first, second, format string) ([]byte, error) {
	return RenderWithLogos(event, first, second, format, Logo{}, Logo{})
}

// RenderWithLogos renders the common poster without a match-specific time.
func RenderWithLogos(event, first, second, format string, firstLogo, secondLogo Logo) ([]byte, error) {
	media, err := encodeScene(context.Background(), Scene{Kind: "match", Header: event, First: first, Second: second, Detail: format, FirstLogo: firstLogo, SecondLogo: secondLogo}, false)
	return media.Data, err
}
func newFace(parsed *opentype.Font, size float64) (font.Face, error) {
	options := opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull}
	primary, err := opentype.NewFace(parsed, &options)
	if err != nil {
		return nil, err
	}
	return &labelFace{Face: primary, primary: parsed, options: options}, nil
}
func (p painter) text(value string, x, y, width int, size float64) error {
	return p.ink(value, x, y, width, size, foreground)
}
func (p painter) ink(value string, x, y, width int, size float64, ink color.Color) error {
	face, err := newFace(p.face, size)
	if err != nil {
		return err
	}
	defer func() { _ = face.Close() }()
	original := value
	value = readableLabel(face, value)
	if value == "" && strings.TrimSpace(original) != "" {
		value = "—"
	}
	value = fitLine(face, value, width)
	x -= font.MeasureString(face, value).Ceil() / 2
	d := font.Drawer{Dst: p.image, Src: image.NewUniform(ink), Face: face, Dot: fixed.P(x, y)}
	d.DrawString(value)
	return nil
}
func renderLogo(dst draw.Image, rect image.Rectangle, logo Logo) {
	bounds := logo.Image.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return
	}
	rect = rect.Inset(8)
	scale := min(float64(rect.Dx())/float64(bounds.Dx()), float64(rect.Dy())/float64(bounds.Dy()))
	width, height := int(float64(bounds.Dx())*scale), int(float64(bounds.Dy())*scale)
	center := rect.Min.Add(image.Pt((rect.Dx()-width)/2, (rect.Dy()-height)/2))
	xdraw.CatmullRom.Scale(dst, image.Rectangle{Min: center, Max: center.Add(image.Pt(width, height))}, logo.Image, bounds, draw.Over, nil)
}
func fitLine(face font.Face, text string, width int) string {
	runes := []rune(text)
	if len(runes) > 200 {
		runes = append(runes[:199], '…')
	}
	text = string(runes)
	for font.MeasureString(face, text).Ceil() > width {
		r := []rune(text)
		if len(r) < 2 {
			break
		}
		text = string(r[:len(r)-2]) + "…"
	}
	return text
}
func nameLines(face font.Face, name string, width int) []string {
	label := readableLabel(face, name)
	words := strings.Fields(label)
	if len(words) == 0 {
		return []string{"TBD"}
	}
	// A single long handle or an unspaced name can use both lines.
	if font.MeasureString(face, words[0]).Ceil() > width {
		cut := 0
		for i := range words[0] {
			if font.MeasureString(face, words[0][:i]).Ceil() > width {
				break
			}
			cut = i
		}
		if cut > 0 {
			return []string{label[:cut], fitLine(face, label[cut:], width)}
		}
	}
	first := ""
	for i, word := range words {
		candidate := strings.TrimSpace(first + " " + word)
		if first != "" && font.MeasureString(face, candidate).Ceil() > width {
			return []string{first, fitLine(face, strings.Join(words[i:], " "), width)}
		}
		first = candidate
	}
	return []string{fitLine(face, first, width)}
}
