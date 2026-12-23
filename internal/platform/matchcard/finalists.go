package matchcard

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"strconv"

	"golang.org/x/image/font"
	"golang.org/x/image/math/fixed"
)

func paintFinalists(p painter, mask *image.Alpha, s Scene) error {
	if err := p.text(s.Footer, 500, 121, 888, 49); err != nil {
		return err
	}
	labels := []string{"Игрок", "Очки", "Верно", "Точно"}
	if s.English {
		labels = []string{"Player", "Points", "Correct", "Exact"}
	}
	result := s.Kind == "ballot"
	if result {
		labels[1], labels[2] = "Голоса", labels[1]
		if s.English {
			labels[1] = "Votes"
		}
	}
	for i, x := range []int{210, 604, 753, 898} {
		if err := p.ink(labels[i], x, 184, 148, 34, muted); err != nil {
			return err
		}
	}
	rows := s.Entries[:min(3, len(s.Entries))]
	for i, entry := range rows {
		y := 261 + i*123 + (3-len(rows))*61
		if err := p.finalist(mask, entry, i, y, result); err != nil {
			return err
		}
	}
	return nil
}

func (p painter) finalist(mask *image.Alpha, e Entry, index, y int, result bool) error {
	box := image.Rect(36, y-56, 964, y+56)
	draw.Draw(p.image, box, image.NewUniform(color.RGBA{R: 24, G: 32, B: 46, A: 255}), image.Point{}, draw.Src)
	accent := image.Rect(box.Min.X, box.Max.Y-3, box.Max.X, box.Max.Y)
	draw.Draw(p.image, accent, image.NewUniform(color.RGBA{R: 61, G: 80, B: 98, A: 255}), image.Point{}, draw.Src)
	draw.Draw(mask, accent, image.Opaque, image.Point{}, draw.Src)
	for dx := -39; dx <= 39; dx++ {
		for dy := -39; dy <= 39; dy++ {
			if r := dx*dx + dy*dy; r >= 35*35 && r <= 39*39 {
				p.image.SetRGBA(93+dx, y+dy, gold)
				mask.SetAlpha(93+dx, y+dy, color.Alpha{A: 255})
			}
		}
	}
	// The native ballot shuffles options. Its letters stay attached to the names.
	tag := fmt.Sprintf("%c", 'A'+index)
	if e.Rank > 0 {
		tag = strconv.Itoa(e.Rank)
	}
	if err := p.ink(tag, 93, y+15, 58, 42, gold); err != nil {
		return err
	}
	if err := p.finalistName(e.Name, y); err != nil {
		return err
	}
	primary, secondary := strconv.Itoa(e.Points), "—"
	if result {
		primary, secondary = strconv.Itoa(e.Votes), primary
	} else if e.Predictions > 0 {
		secondary = fmt.Sprintf("%d%%", e.Correct*100/e.Predictions)
	}
	if err := p.ink(primary, 604, y+15, 144, 42, gold); err != nil {
		return err
	}
	if err := p.text(secondary, 753, y+15, 142, 42); err != nil {
		return err
	}
	return p.text(strconv.Itoa(e.Exact), 898, y+15, 118, 42)
}

func (p painter) finalistName(name string, y int) error {
	face, err := newFace(p.face, 40)
	if err != nil {
		return err
	}
	defer func() { _ = face.Close() }()
	if readableLabel(face, name) == "" {
		name = "—"
	}
	lines := nameLines(face, name, 362)
	d := font.Drawer{Dst: p.image, Src: image.NewUniform(foreground), Face: face}
	for i, line := range lines {
		d.Dot = fixed.P(155, y+14-23*(len(lines)-1)+46*i)
		d.DrawString(line)
	}
	return nil
}
