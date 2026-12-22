package matchcard

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/png"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/soniakeys/quant"
	"github.com/soniakeys/quant/median"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/sync/singleflight"
)

//go:embed assets/player-year.png
var awardPNG []byte
var awardImage = sync.OnceValues(func() (image.Image, error) { return png.Decode(bytes.NewReader(awardPNG)) })
var background = color.RGBA{R: 14, G: 19, B: 29, A: 255}
var foreground = color.RGBA{R: 239, G: 241, B: 245, A: 255}
var muted = color.RGBA{R: 160, G: 170, B: 188, A: 255}
var green = color.RGBA{R: 112, G: 219, B: 173, A: 255}
var gold = color.RGBA{R: 233, G: 193, B: 113, A: 255}

type Entry struct {
	Name        string
	Rank        int
	Previous    *int
	Points      int
	Correct     int
	Predictions int
	Exact       int
}
type Scene struct {
	Kind        string
	Header      string
	First       string
	Second      string
	Score       string
	Winner      int // 0 for no winner, 1 or 2 for the winning side.
	Footer      string
	Detail      string
	Year        int
	English     bool
	Entries     []Entry
	FirstLogo   Logo `json:"-"`
	SecondLogo  Logo `json:"-"`
	LogoVersion string
}
type Media struct {
	Data     []byte
	MIME     string
	Filename string
}
type cachedMedia struct {
	media Media
	until time.Time
}
type MediaStore interface {
	LoadOrRender(context.Context, string, func() (Media, error)) (Media, error)
}

type Renderer struct {
	mu            sync.RWMutex
	flights       singleflight.Group
	Store         MediaStore
	retainedBytes int
	gate          chan struct{}
	cache         map[[32]byte]cachedMedia
}

func NewRenderer() *Renderer {
	return &Renderer{gate: make(chan struct{}, 2), cache: map[[32]byte]cachedMedia{}}
}

var DefaultRenderer = NewRenderer()

// Render serializes expensive encodes and bounds retained media to sixteen entries.
func (r *Renderer) Render(ctx context.Context, s Scene, motion bool) (Media, error) {
	if err := ctx.Err(); err != nil {
		return Media{}, err
	}
	keyData, err := json.Marshal(struct {
		Scene
		Motion bool
	}{s, motion})
	if err != nil {
		return Media{}, err
	}
	key := sha256.Sum256(keyData)
	r.mu.RLock()
	cached, ok := r.cache[key]
	r.mu.RUnlock()
	if ok && time.Now().Before(cached.until) {
		return cached.media, nil
	}
	result := r.flights.DoChan(fmt.Sprintf("%x", key), func() (any, error) {
		render := func() (Media, error) {
			select {
			case r.gate <- struct{}{}:
				defer func() { <-r.gate }()
			case <-ctx.Done():
				return Media{}, ctx.Err()
			}
			return encodeScene(ctx, s, motion)
		}
		var media Media
		if motion && r.Store != nil && (s.Kind == "match" || s.Kind == "result") {
			media, err = r.Store.LoadOrRender(ctx, fmt.Sprintf("v2:%x", key), render)
		} else {
			media, err = render()
		}
		if err != nil {
			return Media{}, err
		}
		r.remember(key, media)
		return media, nil
	})
	select {
	case <-ctx.Done():
		return Media{}, ctx.Err()
	case rendered := <-result:
		if rendered.Err != nil {
			return Media{}, rendered.Err
		}
		return rendered.Val.(Media), nil
	}
}

func (r *Renderer) remember(key [32]byte, media Media) {
	r.mu.Lock()
	defer r.mu.Unlock()
	const maxEntries, maxBytes = 16, 24 << 20
	if len(media.Data) > maxBytes {
		return
	}
	now := time.Now()
	for existingKey, entry := range r.cache {
		if existingKey == key || !now.Before(entry.until) {
			delete(r.cache, existingKey)
			r.retainedBytes -= len(entry.media.Data)
		}
	}
	for len(r.cache) >= maxEntries || r.retainedBytes+len(media.Data) > maxBytes {
		var oldestKey [32]byte
		var oldest time.Time
		for existingKey, entry := range r.cache {
			if oldest.IsZero() || entry.until.Before(oldest) {
				oldestKey, oldest = existingKey, entry.until
			}
		}
		r.retainedBytes -= len(r.cache[oldestKey].media.Data)
		delete(r.cache, oldestKey)
	}
	r.retainedBytes += len(media.Data)
	r.cache[key] = cachedMedia{media, now.Add(5 * time.Minute)}
}

func encodeScene(ctx context.Context, s Scene, motion bool) (Media, error) {
	first, mask, err := paintScene(s, 1)
	if err != nil {
		return Media{}, err
	}
	var data bytes.Buffer
	if !motion {
		err = png.Encode(&data, first)
		return Media{data.Bytes(), "image/png", "card.png"}, err
	}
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
	var previous *image.Paletted
	for i := 0; i < 24; i++ {
		if err := ctx.Err(); err != nil {
			return Media{}, err
		}
		progress := float64(i) / 23
		var frame *image.RGBA
		if s.Kind == "ranking" {
			frame, _, err = paintScene(s, progress)
			if err != nil {
				return Media{}, err
			}
		} else {
			frame = shine(first, mask, progress)
		}
		pal, err := palettedFrame(frame, quantized, colors, indexes)
		if err != nil {
			return Media{}, err
		}
		encoded := pal
		if previous != nil {
			encoded = pal.SubImage(changedBounds(previous, pal)).(*image.Paletted)
		}
		anim.Image = append(anim.Image, encoded)
		anim.Disposal = append(anim.Disposal, gif.DisposalNone)
		previous = pal
		anim.Delay = append(anim.Delay, 6)
	}
	anim.Delay[len(anim.Delay)-1] = 300
	if err = gif.EncodeAll(&data, anim); err != nil {
		return Media{}, err
	}
	if data.Len() > 8<<20 {
		return Media{}, fmt.Errorf("card animation exceeds size limit")
	}
	return Media{data.Bytes(), "image/gif", "card.gif"}, nil
}
func paintScene(s Scene, progress float64) (*image.RGBA, *image.Alpha, error) {
	height := 600
	if s.Kind == "match" {
		height = 500
	}
	if s.Kind == "result" {
		height = 360
	}
	if s.Kind == "award" {
		height = 800
	}
	im := image.NewRGBA(image.Rect(0, 0, 1000, height))
	draw.Draw(im, im.Bounds(), image.NewUniform(background), image.Point{}, draw.Src)
	mask := image.NewAlpha(im.Bounds())
	f, err := cardFont()
	if err != nil {
		return nil, nil, err
	}
	p := painter{im, f}
	if err = p.ink(s.Header, 500, 60, 888, 36, muted); err != nil {
		return nil, nil, err
	}
	switch s.Kind {
	case "match", "result":
		err = paintMatch(p, mask, s)
	case "ranking":
		err = paintRanking(p, s, progress)
	case "finalists":
		err = paintFinalists(p, mask, s)
	case "award":
		err = paintAward(p, mask, s)
	default:
		err = fmt.Errorf("unknown card kind")
	}
	return im, mask, err
}
func paintMatch(p painter, mask *image.Alpha, s Scene) error {
	for i, item := range []struct {
		name string
		logo Logo
	}{{s.First, s.FirstLogo}, {s.Second, s.SecondLogo}} {
		x := 250 + i*500
		rect := image.Rect(x-70, 94, x+70, 234)
		if item.logo.Image != nil {
			renderLogo(p.image, rect, item.logo)
			addLogoMask(mask, rect, item.logo)
		} else {
			if err := p.text(initials(item.name), x, 193, 124, 60); err != nil {
				return err
			}
		}
		ink := foreground
		if s.Kind == "result" && s.Winner == i+1 {
			ink = green
		}
		if err := p.lines(item.name, x, 282, 420, 52, 56, ink); err != nil {
			return err
		}
	}
	center := "VS"
	size := 36.0
	if s.Kind == "result" {
		center = s.Score
		size = 60
	}
	if err := p.ink(center, 500, 183, 180, size, foreground); err != nil {
		return err
	}
	if s.Kind == "result" {
		return nil
	}
	p.rule(360)
	if err := p.text(s.Footer, 500, 424, 888, 48); err != nil {
		return err
	}
	return p.ink(s.Detail, 500, 480, 888, 36, muted)
}
func paintRanking(p painter, s Scene, progress float64) error {
	if err := p.text(s.Footer, 500, 119, 888, 42); err != nil {
		return err
	}
	p.rule(158)
	ease := progress * progress * (3 - 2*progress)
	// Separate horizontal lanes keep names apart while rows exchange places.
	for i, row := range s.Entries[:min(3, len(s.Entries))] {
		from := row.Rank
		if row.Previous != nil && *row.Previous >= 1 && *row.Previous <= 3 {
			from = *row.Previous
		}
		y := int(230 + float64(from-1)*112*(1-ease) + float64(i)*112*ease)
		lane := int(math.Sin(progress*math.Pi) * float64(i-1) * 90)
		rank := row.Rank
		if progress < 0.5 {
			rank = from
		}
		if err := p.text(strconv.Itoa(rank), 88+lane, y, 70, 42); err != nil {
			return err
		}
		if err := p.text(row.Name, 340+lane, y, 360, 46); err != nil {
			return err
		}
		if err := p.text(strconv.Itoa(row.Points), 741+lane, y, 110, 44); err != nil {
			return err
		}
		delta := "•"
		ink := muted
		if row.Previous != nil {
			d := *row.Previous - row.Rank
			if d > 0 {
				delta = fmt.Sprintf("↑ %d", d)
				ink = green
			} else if d < 0 {
				delta = fmt.Sprintf("↓ %d", -d)
			}
		}
		if err := p.ink(delta, 888+lane, y, 120, 34, ink); err != nil {
			return err
		}
	}
	p.rule(520)
	return p.ink(s.Detail, 500, 568, 888, 32, muted)
}
func paintFinalists(p painter, mask *image.Alpha, s Scene) error {
	if err := p.text(s.Footer, 500, 123, 888, 46); err != nil {
		return err
	}
	for i, row := range s.Entries[:min(3, len(s.Entries))] {
		x := 500 + (2*i-min(3, len(s.Entries))+1)*160
		for y := 194; y < 290; y++ {
			for px := x - 48; px < x+48; px++ {
				radius := math.Hypot(float64(px-x), float64(y-242))
				if radius > 45 && radius < 48 {
					p.image.Set(px, y, muted)
					mask.SetAlpha(px, y, color.Alpha{A: 255})
				}
			}
		}
		if err := p.text(initials(row.Name), x, 260, 86, 42); err != nil {
			return err
		}
		if err := p.lines(row.Name, x, 352, 284, 42, 49, foreground); err != nil {
			return err
		}
		accuracy := 0
		if row.Predictions > 0 {
			accuracy = row.Correct * 100 / row.Predictions
		}
		if err := p.ink(fmt.Sprintf("%d · %d%% · %d", row.Points, accuracy, row.Exact), x, 466, 294, 33, gold); err != nil {
			return err
		}
	}
	p.rule(510)
	return p.ink(s.Detail, 500, 561, 888, 30, muted)
}
func paintAward(p painter, mask *image.Alpha, s Scene) error {
	object, err := awardImage()
	if err != nil {
		return err
	}
	rect := image.Rect(350, 104, 650, 540)
	renderLogo(p.image, rect, Logo{Image: object})
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			c := p.image.RGBAAt(x, y)
			if c.R > 65 && float64(c.R) > float64(c.G)*1.1 && float64(c.G) > float64(c.B)*1.25 {
				mask.SetAlpha(x, y, color.Alpha{A: 255})
			}
		}
	}
	if err = p.ink(strconv.Itoa(s.Year), 500, 499, 190, 40, gold); err != nil {
		return err
	}
	if err = p.text(s.Footer, 500, 617, 888, 60); err != nil {
		return err
	}
	if err = p.lines(s.First, 500, 685, 850, 48, 54, foreground); err != nil {
		return err
	}
	return p.ink(s.Detail, 500, 776, 888, 32, muted)
}
func initials(s string) string {
	r := []rune(strings.Map(func(c rune) rune {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			return c
		}
		return -1
	}, s))
	if len(r) == 0 {
		return "—"
	}
	return strings.ToUpper(string(r[:min(2, len(r))]))
}
func (p painter) rule(y int) {
	draw.Draw(p.image, image.Rect(56, y, 944, y+1), image.NewUniform(color.RGBA{R: 43, G: 50, B: 63, A: 255}), image.Point{}, draw.Src)
}
func (p painter) lines(value string, x, y, width int, size float64, step int, ink color.Color) error {
	face, err := newFace(p.face, size)
	if err != nil {
		return err
	}
	lines := nameLines(face, value, width)
	_ = face.Close()
	for i, line := range lines {
		if err := p.ink(line, x, y+i*step, width, size, ink); err != nil {
			return err
		}
	}
	return nil
}
func addLogoMask(mask *image.Alpha, rect image.Rectangle, logo Logo) {
	rect = rect.Inset(8)
	b := logo.Image.Bounds()
	if b.Dx() == 0 || b.Dy() == 0 {
		return
	}
	scale := min(float64(rect.Dx())/float64(b.Dx()), float64(rect.Dy())/float64(b.Dy()))
	w, h := int(float64(b.Dx())*scale), int(float64(b.Dy())*scale)
	x := rect.Min.X + (rect.Dx()-w)/2
	y := rect.Min.Y + (rect.Dy()-h)/2
	xdraw.CatmullRom.Scale(mask, image.Rect(x, y, x+w, y+h), logo.Image, b, draw.Src, nil)
}
func shine(base *image.RGBA, mask *image.Alpha, progress float64) *image.RGBA {
	im := image.NewRGBA(base.Bounds())
	copy(im.Pix, base.Pix)
	phase := -0.3 + 1.8*progress
	for y := 0; y < im.Bounds().Dy(); y++ {
		for x := 0; x < im.Bounds().Dx(); x++ {
			if mask.AlphaAt(x, y).A == 0 {
				continue
			}
			distance := float64(x)/1000 + float64(y)/float64(im.Bounds().Dy())*.2 - phase
			mix := .25 * math.Exp(-(distance/.065)*(distance/.065))
			c := im.RGBAAt(x, y)
			c.R += uint8(float64(255-c.R) * mix)
			c.G += uint8(float64(255-c.G) * mix)
			c.B += uint8(float64(255-c.B) * mix)
			im.SetRGBA(x, y, c)
		}
	}
	return im
}

func changedBounds(previous, current *image.Paletted) image.Rectangle {
	changed := image.Rectangle{}
	for y := current.Rect.Min.Y; y < current.Rect.Max.Y; y++ {
		for x := current.Rect.Min.X; x < current.Rect.Max.X; x++ {
			if previous.ColorIndexAt(x, y) != current.ColorIndexAt(x, y) {
				changed = changed.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	if changed.Empty() {
		return image.Rect(0, 0, 1, 1)
	}
	return changed
}

func palettedFrame(frame *image.RGBA, quantized quant.Palette, colors color.Palette, indexes map[color.RGBA]uint8) (*image.Paletted, error) {
	pal := image.NewPaletted(frame.Bounds(), colors)
	for y := frame.Bounds().Min.Y; y < frame.Bounds().Max.Y; y++ {
		for x := frame.Bounds().Min.X; x < frame.Bounds().Max.X; x++ {
			pixel := frame.RGBAAt(x, y)
			index, ok := indexes[pixel]
			if !ok {
				nearest := quantized.IndexNear(pixel)
				if nearest < 0 || nearest > 255 {
					return nil, fmt.Errorf("invalid GIF palette index")
				}
				index = uint8(nearest)
				indexes[pixel] = index
			}
			pal.SetColorIndex(x, y, index)
		}
	}
	return pal, nil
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
