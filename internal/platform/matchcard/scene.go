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
	"image/png"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/image/vector"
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
	Votes       int `json:",omitempty"`
	Name        string
	Rank        int
	Previous    *int
	Points      int
	Correct     int
	Predictions int
	Exact       int
}
type ScoreRow struct {
	First, Second, Score string
	Date                 string `json:",omitempty"`
	Corrected            bool
}

type Scene struct {
	Scores      []ScoreRow `json:",omitempty"`
	Kind        string
	Header      string
	First       string
	Second      string
	Score       string
	StatusLabel string `json:",omitempty"`
	Series      string `json:",omitempty"`
	Winner      int    // 0 for no winner, 1 or 2 for the winning side.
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
	remote        *remoteEncoder
	retainedBytes int
	gate          chan struct{}
	cache         map[[32]byte]cachedMedia
}

func NewRenderer() *Renderer {
	return &Renderer{gate: make(chan struct{}, 2), cache: map[[32]byte]cachedMedia{}}
}

var DefaultRenderer = NewRenderer()

// Render limits concurrent encodes and retains at most sixteen entries.
func (r *Renderer) Render(ctx context.Context, s Scene, motion bool) (Media, error) {
	if err := ctx.Err(); err != nil {
		return Media{}, err
	}
	if version := s.FirstLogo.Key + ":" + s.SecondLogo.Key; version != ":" && version != s.LogoVersion {
		s.LogoVersion = version + ":" + s.LogoVersion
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
		media, err := r.load(ctx, s, motion, key)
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
	first, mask, err := paintScene(s)
	if err != nil {
		return Media{}, err
	}
	var data bytes.Buffer
	if !motion {
		err = png.Encode(&data, first)
		return Media{data.Bytes(), "image/png", "card.png"}, err
	}
	return encodeAnimation(ctx, first, mask)
}

func paintScene(s Scene) (*image.RGBA, *image.Alpha, error) {
	height := sceneHeight(s)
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
	case "player":
		err = paintPlayer(p, mask, s)
	case "ranking":
		err = paintRanking(p, mask, s)
	case "scores", "schedule":
		err = paintScores(p, mask, s)
	case "milestone", "record":
		err = paintMilestone(p, mask, s)
	case "finalists", "ballot":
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
		if err := p.teamMark(mask, x, item.name, item.logo); err != nil {
			return err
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
		if s.Series != "" {
			if err := p.ink(s.Series, 500, 229, 180, 34, muted); err != nil {
				return err
			}
		}
		if s.StatusLabel != "" {
			p.rule(360)
			return p.ink(s.StatusLabel, 500, 424, 888, 46, gold)
		}
		return nil
	}
	p.rule(360)
	if err := p.text(s.Footer, 500, 424, 888, 48); err != nil {
		return err
	}
	return p.ink(s.Detail, 500, 480, 888, 36, muted)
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
	var letters []rune
	for _, word := range strings.Fields(s) {
		hasFirstWord := len(letters) > 0
		for _, c := range word {
			if !unicode.IsLetter(c) && !unicode.IsDigit(c) {
				continue
			}
			if hasFirstWord {
				return string([]rune{letters[0], unicode.ToUpper(c)})
			}
			letters = append(letters, unicode.ToUpper(c))
			if len(letters) == 2 {
				break
			}
		}
	}
	if len(letters) == 0 {
		return "—"
	}
	return string(letters)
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
func (p painter) teamMark(mask *image.Alpha, x int, name string, logo Logo) error {
	if logo.Image != nil {
		rect := image.Rect(x-70, 94, x+70, 234)
		mark := image.NewAlpha(rect)
		renderLogo(mark, rect, logo)
		// Some sources return a transparent image instead of a missing file.
		for _, alpha := range mark.Pix {
			if alpha != 0 {
				renderLogo(p.image, rect, logo)
				draw.Draw(mask, rect, mark, rect.Min, draw.Src)
				return nil
			}
		}
	}
	rect := image.Rect(x-76, 100, x+76, 228)
	outline := vector.NewRasterizer(rect.Dx(), rect.Dy())
	outline.MoveTo(0, 0)
	outline.LineTo(152, 0)
	outline.LineTo(152, 91)
	outline.LineTo(76, 128)
	outline.LineTo(0, 91)
	outline.ClosePath()
	outline.Draw(p.image, rect, image.NewUniform(color.RGBA{R: 18, G: 47, B: 58, A: 255}), image.Point{})

	// Keep the glint off the initials, including wide CJK glyphs.
	outline.Reset(rect.Dx(), rect.Dy())
	outline.MoveTo(0, 0)
	outline.LineTo(152, 0)
	outline.LineTo(145, 7)
	outline.LineTo(7, 7)
	outline.ClosePath()
	outline.MoveTo(0, 80)
	outline.LineTo(76, 117)
	outline.LineTo(152, 80)
	outline.LineTo(152, 91)
	outline.LineTo(76, 128)
	outline.LineTo(0, 91)
	outline.ClosePath()
	outline.Draw(mask, rect, image.Opaque, image.Point{})
	draw.DrawMask(p.image, rect, image.NewUniform(color.RGBA{R: 68, G: 199, B: 181, A: 255}), image.Point{}, mask, rect.Min, draw.Over)
	return p.text(initials(name), x, 176, 132, 52)
}
func sceneHeight(s Scene) int {
	switch s.Kind {
	case "scores", "schedule":
		return 222 + min(6, len(s.Scores))*92
	case "player":
		return 420
	case "match":
		return 500
	case "result":
		if s.StatusLabel != "" {
			return 456
		}
		return 360
	case "award":
		return 800
	default:
		return 600
	}
}

func (r *Renderer) load(ctx context.Context, s Scene, motion bool, key [32]byte) (Media, error) {
	// Never queue behind encoders while holding a cache transaction.
	select {
	case r.gate <- struct{}{}:
		defer func() { <-r.gate }()
	case <-ctx.Done():
		return Media{}, ctx.Err()
	}
	render := func() (Media, error) {
		return r.encode(ctx, s, motion)
	}
	if motion && r.Store != nil && (s.Kind == "match" || s.Kind == "result") {
		return r.Store.LoadOrRender(ctx, fmt.Sprintf("v5:%x", key), render)
	}
	return render()
}

func (r *Renderer) encode(ctx context.Context, s Scene, motion bool) (Media, error) {
	if r.remote != nil {
		media, err := r.remote.encode(ctx, s, motion)
		if err == nil || motion || ctx.Err() != nil {
			return media, err
		}
		// Keep still cards available when the sidecar is down.
	}
	return encodeScene(ctx, s, motion)
}
