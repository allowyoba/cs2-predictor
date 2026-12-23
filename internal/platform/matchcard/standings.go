package matchcard

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"strconv"
)

// Keep today's positions fixed even when a client shows only the first frame.
func paintRanking(p painter, mask *image.Alpha, s Scene) error {
	if err := p.text(s.Footer, 500, 126, 888, 48); err != nil {
		return err
	}
	if len(s.Entries) == 0 {
		p.rule(211)
		p.rule(413)
		return p.ink(s.Detail, 500, 330, 880, 48, green)
	}
	entries := s.Entries[:min(3, len(s.Entries))]
	for i, row := range entries {
		y := 205 + i*112 + (3-len(entries))*56
		ink := green
		if row.Rank == 1 {
			ink = gold
		}
		strip := image.Rect(56, y-45, 944, y+45)
		draw.Draw(p.image, strip, image.NewUniform(color.RGBA{R: 24, G: 32, B: 46, A: 255}), image.Point{}, draw.Src)
		accent := image.Rect(56, y-45, 64, y+45)
		draw.Draw(p.image, accent, image.NewUniform(ink), image.Point{}, draw.Src)
		draw.Draw(mask, accent, image.Opaque, image.Point{}, draw.Src)
		if err := p.ink(strconv.Itoa(row.Rank), 126, y+15, 95, 42, ink); err != nil {
			return err
		}
		if err := p.text(row.Name, 399, y+15, 420, 42); err != nil {
			return err
		}
		if err := p.text(strconv.Itoa(row.Points), 724, y+15, 180, 44); err != nil {
			return err
		}
		delta := "·"
		movement := muted
		if row.Previous != nil && *row.Previous > 0 {
			d := *row.Previous - row.Rank
			if d > 0 {
				delta = fmt.Sprintf("↑ %d", d)
				movement = green
			} else if d < 0 {
				delta = fmt.Sprintf("↓ %d", -d)
			}
		}
		if err := p.ink(delta, 877, y+11, 112, 30, movement); err != nil {
			return err
		}
		line := image.Rect(68, y+43, 944, y+45)
		draw.Draw(p.image, line, image.NewUniform(color.RGBA{R: 46, G: 78, B: 89, A: 255}), image.Point{}, draw.Src)
		draw.Draw(mask, line, image.Opaque, image.Point{}, draw.Src)
	}
	return p.ink(s.Detail, 500, 555, 888, 31, muted)
}

func paintMilestone(p painter, mask *image.Alpha, s Scene) error {
	const radius = 136
	for x := -radius; x <= radius; x++ {
		for y := -radius; y <= radius; y++ {
			r := math.Hypot(float64(x), float64(y))
			if r > radius {
				continue
			}
			var ink color.RGBA
			switch {
			case r > 128 && math.Mod(math.Atan2(float64(y), float64(x))+math.Pi, math.Pi/12) < 0.20:
				ink = gold
			case r >= 115 && r < 118:
				ink = green
			default:
				continue
			}
			p.image.SetRGBA(x+500, y+235, ink)
			mask.SetAlpha(x+500, y+235, color.Alpha{A: 255})
		}
	}
	if err := p.ink(s.Score, 500, 265, 215, 82, gold); err != nil {
		return err
	}
	if err := p.ink(s.Footer, 500, 431, 894, 43, green); err != nil {
		return err
	}
	return p.lines(s.First, 500, 502, 882, 49, 56, foreground)
}

func paintScores(p painter, mask *image.Alpha, s Scene) error {
	if err := p.text(s.Footer, 500, 124, 866, 46); err != nil {
		return err
	}
	corrected := false
	for i, r := range s.Scores[:min(6, len(s.Scores))] {
		y := 201 + i*92
		p.rule(y - 48)
		if err := p.text(r.First, 225, y+13, 344, 37); err != nil {
			return err
		}
		if err := p.text(r.Second, 775, y+13, 344, 37); err != nil {
			return err
		}
		if s.Kind == "schedule" {
			if err := p.ink(r.Date, 500, y-9, 186, 32, muted); err != nil {
				return err
			}
			if err := p.ink(r.Score, 500, y+29, 186, 40, gold); err != nil {
				return err
			}
			bar := image.Rect(444, y+35, 556, y+38)
			draw.Draw(p.image, bar, image.NewUniform(gold), image.Point{}, draw.Src)
			draw.Draw(mask, bar, image.Opaque, image.Point{}, draw.Src)
			continue
		}
		score, ink := r.Score, green
		if r.Corrected {
			score += "*"
			ink = gold
			corrected = true
		}
		if err := p.ink(score, 500, y+15, 188, 43, ink); err != nil {
			return err
		}
		bar := image.Rect(444, y+30, 556, y+33)
		draw.Draw(p.image, bar, image.NewUniform(ink), image.Point{}, draw.Src)
		draw.Draw(mask, bar, image.Opaque, image.Point{}, draw.Src)
	}
	if !corrected {
		return nil
	}
	label := "* Счёт исправлен"
	if s.English {
		label = "* Corrected score"
	}
	return p.ink(label, 500, p.image.Bounds().Dy()-25, 810, 29, muted)
}

func paintPlayer(p painter, mask *image.Alpha, s Scene) error {
	if err := p.text(s.Footer, 500, 130, 870, 48); err != nil {
		return err
	}
	if len(s.Entries) == 0 {
		return nil
	}
	entry := s.Entries[0]
	if entry.Predictions <= 0 {
		return nil
	}
	rank := fmt.Sprintf("#%d", entry.Rank)
	if entry.Previous != nil && *entry.Previous != entry.Rank {
		rank += fmt.Sprintf(" (%+d)", *entry.Previous-entry.Rank)
	}
	accuracy := (entry.Correct*100 + entry.Predictions/2) / entry.Predictions
	labels := []string{"Место в группе", "Очки за день", "Верные исходы"}
	if s.English {
		labels = []string{"Group rank", "Points today", "Outcomes"}
	}
	values := []string{rank, fmt.Sprintf("%+d", entry.Points), fmt.Sprintf("%d%%", accuracy)}
	p.rule(160)
	for i, label := range labels {
		x := 195 + 305*i
		if err := p.ink(label, x, 213, 284, 30, muted); err != nil {
			return err
		}
		ink := green
		if i == 0 {
			ink = gold
		}
		if err := p.ink(values[i], x, 294, 260, 64, ink); err != nil {
			return err
		}
		bar := image.Rect(x-65, 311, x+65, 314)
		draw.Draw(p.image, bar, image.NewUniform(ink), image.Point{}, draw.Src)
		draw.Draw(mask, bar, image.Opaque, image.Point{}, draw.Src)
	}
	return p.ink(s.Detail, 500, 376, 890, 32, muted)
}
