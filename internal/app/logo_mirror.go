package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

// LogoMirror caches team crests with one request at a time and a pause between
// requests. Per-pass, response-size and timeout limits keep the job small even when the
// catalogue grows.
//
// Fetch only catalogue URLs whose bytes aren't already cached. The User-Agent
// identifies the bot and gives operators a way to reach us.
//
// Failures wait for the next pass; there's no retry loop. The app can show team
// initials while a crest is unavailable.
type LogoMirror struct {
	Cache enrichment.TeamLogoCache
	// Games mirrors each discipline's own logo from its publisher, on the
	// same terms as the crests; nil leaves the app naming games in words.
	Games  enrichment.GameLogoCache
	Client *http.Client
	Clock  common.Clock
	Lock   common.ClusterLock
	Log    *slog.Logger

	// MaxPerRun bounds one pass; zero uses LogoMirrorMaxPerRun.
	MaxPerRun int
	// Pause is the gap between two fetches; zero uses LogoMirrorPause.
	// Never set this to zero meaning "no pause" — pass a tiny duration in
	// tests instead, so the shape of the code stays honest about waiting.
	Pause time.Duration
	// RecheckAfter is how long a crest is trusted before it is worth
	// asking about again; zero uses LogoMirrorRecheckAfter.
	RecheckAfter time.Duration
}

const (
	// LogoMirrorMaxPerRun is how many crests one pass will fetch. Thirty
	// teams is a full HLTV ranking, so a first run covers everything and
	// every later run does nothing at all.
	LogoMirrorMaxPerRun = 30
	// LogoMirrorPause is the gap between requests. Two seconds is far
	// slower than anything a person browsing the same site would produce,
	// which is the bar worth clearing.
	LogoMirrorPause = 2 * time.Second
	// LogoMirrorMaxBytes rejects anything larger than a logo could
	// reasonably be. Team crests are 50-pixel PNGs; a publisher's own game
	// logo runs to a few tens of kilobytes, and half a megabyte is still
	// far above both.
	LogoMirrorMaxBytes = 512 * 1024
	// LogoMirrorTimeout bounds one fetch.
	LogoMirrorTimeout = 15 * time.Second
	// LogoMirrorUserAgent identifies the bot to whoever is being asked.
	LogoMirrorUserAgent = "cybersport-predictor-logo-mirror/1.0 (+https://github.com/allowyoba/cybersport-predictor)"
	// LogoMirrorRecheckAfter is how long a stored crest is trusted.
	//
	// A team rebrands every few years, so thirty days is already far more
	// often than the picture changes. It is a floor, not a
	// schedule: nothing is re-checked before this, and even after it a
	// crest is only looked at when that team is about to play.
	LogoMirrorRecheckAfter = 30 * 24 * time.Hour
	// LogoMirrorMatchWindow is how far ahead a match counts as "about to
	// be played" for re-checking a crest.
	LogoMirrorMatchWindow = 48 * time.Hour
	// LogoMirrorMeasurePerRun bounds the local measurement half of a pass.
	// Decoding a 2 KB crest is cheap, but a job that decodes the whole
	// table on one tick is a job that can surprise somebody.
	LogoMirrorMeasurePerRun = 50
	// LogoMirrorRecheckPerRun bounds the revalidation half of a pass,
	// separately from and smaller than the first-fetch half: these are
	// requests for something we already have, so they should never crowd
	// out the ones for something we don't.
	LogoMirrorRecheckPerRun = 5
)

// allowedLogoTypes is what we are willing to store and serve back. An
// allow-list rather than a block-list: this is somebody else's bytes going
// out under our own origin, and "not obviously bad" isn't good enough.
var allowedLogoTypes = map[string]bool{
	"image/png":     true,
	"image/jpeg":    true,
	"image/webp":    true,
	"image/gif":     true,
	"image/svg+xml": true,
}

// Dispatch runs one pass under the cluster lock, so two instances never
// fetch the same crest twice.
func (m *LogoMirror) Dispatch(ctx context.Context) {
	if m.Cache == nil || m.Client == nil {
		return
	}
	if _, err := m.Lock.Execute(ctx, "cs2predictor:logo-mirror", m.run); err != nil {
		m.Log.Error("logo mirror pass failed", "reason", common.OperationalFailure(err))
	}
}

func (m *LogoMirror) run(ctx context.Context) error {
	m.mirrorGames(ctx)

	// Before anything goes out: measure what is already here. A crest
	// mirrored before the measurement existed would otherwise never be
	// measured, because fetching is what triggers it and nothing will
	// fetch an image it already has.
	m.measureStored(ctx)

	pending, err := m.Cache.PendingLogos(ctx, m.maxPerRun())
	if err != nil {
		return err
	}
	// Crests we already have, for teams about to play, that nobody has
	// asked about in a long time. Appended after the missing ones so a
	// pass always spends its budget on what is absent before what is
	// merely old — and these are conditional requests, so the usual answer
	// is a 304 with no image attached.
	stale, err := m.Cache.StaleLogos(ctx, m.Clock.Now().Add(-m.recheckAfter()), LogoMirrorMatchWindow, LogoMirrorRecheckPerRun)
	if err != nil {
		m.Log.Warn("crest revalidation skipped", "reason", common.OperationalFailure(err))
	}
	pending = append(pending, stale...)
	if len(pending) == 0 {
		return nil
	}

	var stored, unchanged int
	for i, need := range pending {
		// The pause goes before every request but the first: a pass that
		// has one crest to fetch should not sit still for no reason.
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(m.pause()):
			}
		}
		logo, err := m.fetch(ctx, need)
		if err != nil {
			m.Log.Warn("crest fetch skipped", "source", need.Source, "reason", common.OperationalFailure(err))
			continue
		}
		if logo == nil {
			// Unchanged. Nothing came over the wire but the headers, and
			// all that is recorded is that we asked.
			unchanged++
			if err := m.Cache.TouchLogo(ctx, need.TeamID, need.Source, m.Clock.Now().UTC()); err != nil {
				m.Log.Warn("crest check timestamp not recorded", "reason", common.OperationalFailure(err))
			}
			continue
		}
		if err := m.Cache.SaveLogo(ctx, *logo); err != nil {
			m.Log.Error("crest save failed", "reason", common.OperationalFailure(err))
			continue
		}
		stored++
	}
	if stored > 0 || unchanged > 0 {
		m.Log.Info("team crests mirrored", "stored", stored, "unchanged", unchanged, "considered", len(pending))
	}
	return nil
}

// mirrorGames fetches each game's logo once, from the publisher's own
// CDN. There are two of them and they change about as often as a game is
// rebranded, so this does nothing on all but the first pass.
func (m *LogoMirror) mirrorGames(ctx context.Context) {
	if m.Games == nil {
		return
	}
	pending, err := m.Games.PendingGameLogos(ctx)
	if err != nil {
		m.Log.Warn("game logo mirror skipped", "reason", common.OperationalFailure(err))
		return
	}
	for i, need := range pending {
		if i > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(m.pause()):
			}
		}
		fetched, err := m.fetch(ctx, enrichment.TeamLogoNeed{SourceURL: need.SourceURL})
		if err != nil || fetched == nil {
			if err != nil {
				m.Log.Warn("game logo fetch skipped", "game", need.Game, "reason", common.OperationalFailure(err))
			}
			continue
		}
		var isLight *bool
		if light, ok := logoIsLight(fetched.Bytes); ok {
			isLight = &light
		}
		if err := m.Games.SaveGameLogo(ctx, enrichment.GameLogo{
			Game: need.Game, SourceURL: need.SourceURL, ContentType: fetched.ContentType,
			Bytes: fetched.Bytes, Digest: fetched.Digest, ETag: fetched.ETag,
			LastModified: fetched.LastModified, IsLight: isLight, FetchedAt: fetched.FetchedAt,
		}); err != nil {
			m.Log.Error("game logo save failed", "game", need.Game, "reason", common.OperationalFailure(err))
			continue
		}
		m.Log.Info("game logo mirrored", "game", need.Game)
	}
}

// measureStored decides the chip for crests already held. No network at
// all: the bytes are in the database, and re-downloading them to look at
// them would be exactly the traffic this whole mirror exists to avoid.
func (m *LogoMirror) measureStored(ctx context.Context) {
	stored, err := m.Cache.UnmeasuredLogos(ctx, LogoMirrorMeasurePerRun)
	if err != nil {
		m.Log.Warn("crest measurement skipped", "reason", common.OperationalFailure(err))
		return
	}
	var measured int
	for _, logo := range stored {
		light, ok := logoIsLight(logo.Bytes)
		if !ok {
			// Unmeasurable — an SVG, most likely. Left unrecorded rather
			// than guessed at: a wrong chip is what this is here to avoid.
			continue
		}
		if err := m.Cache.SetLogoLightness(ctx, logo.TeamID, logo.Source, light); err != nil {
			m.Log.Warn("crest measurement not recorded", "reason", common.OperationalFailure(err))
			continue
		}
		measured++
	}
	if measured > 0 {
		m.Log.Info("team crests measured", "measured", measured, "considered", len(stored))
	}
}

func validateLogoRequest(req *http.Request) error {
	if req.URL.Scheme != "https" || req.URL.Hostname() == "" || req.URL.User != nil {
		return fmt.Errorf("crest requires a valid HTTPS URL without credentials")
	}
	return nil
}

func logoHTTPClient(base *http.Client) *http.Client {
	client := *base
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := validateLogoRequest(req); err != nil {
			return err
		}
		if base.CheckRedirect != nil {
			return base.CheckRedirect(req, via)
		}
		if len(via) >= 10 {
			return fmt.Errorf("too many crest redirects")
		}
		return nil
	}
	return &client
}

// fetch performs exactly one request, and refuses anything that doesn't
// look like the small image it asked for.
//
// Returns (nil, nil) when the far end says the picture hasn't changed —
// the politest possible outcome, and the usual one for a revalidation.
func (m *LogoMirror) fetch(ctx context.Context, need enrichment.TeamLogoNeed) (*enrichment.TeamLogo, error) {
	ctx, cancel := context.WithTimeout(ctx, LogoMirrorTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, need.SourceURL, nil)
	if err != nil {
		return nil, err
	}
	if err := validateLogoRequest(req); err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", LogoMirrorUserAgent)
	req.Header.Set("Accept", "image/png,image/jpeg,image/webp,image/svg+xml,image/*")
	// Conditional whenever there is something to be conditional about: the
	// CDN then answers 304 and sends no image at all.
	if need.ETag != "" {
		req.Header.Set("If-None-Match", need.ETag)
	}
	if need.LastModified != "" {
		req.Header.Set("If-Modified-Since", need.LastModified)
	}

	resp, err := logoHTTPClient(m.Client).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Drained so the connection can be reused instead of torn down and
		// redialled on the next crest — fewer connections is also politer.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, LogoMirrorMaxBytes))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode == http.StatusNotModified {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("crest request returned %d", resp.StatusCode)
	}

	contentType := strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0])
	if !allowedLogoTypes[strings.ToLower(contentType)] {
		return nil, fmt.Errorf("refusing content type %q", contentType)
	}

	// One byte over the cap is a refusal, not a truncation: half an image
	// stored as a whole one is worse than no image.
	body, err := io.ReadAll(io.LimitReader(resp.Body, LogoMirrorMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("crest response was empty")
	}
	if len(body) > LogoMirrorMaxBytes {
		return nil, fmt.Errorf("crest larger than %d bytes", LogoMirrorMaxBytes)
	}

	sum := sha256.Sum256(body)
	// Measured here, once, while the bytes are in hand — see
	// logoIsLight. An unmeasurable format leaves it unrecorded.
	var isLight *bool
	if light, ok := logoIsLight(body); ok {
		isLight = &light
	}
	return &enrichment.TeamLogo{
		TeamID: need.TeamID, Source: need.Source, SourceURL: need.SourceURL,
		ContentType: contentType, Bytes: body,
		ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified"), IsLight: isLight,
		Digest: hex.EncodeToString(sum[:])[:16], FetchedAt: m.Clock.Now().UTC(),
	}, nil
}

func (m *LogoMirror) maxPerRun() int {
	if m.MaxPerRun > 0 {
		return m.MaxPerRun
	}
	return LogoMirrorMaxPerRun
}

func (m *LogoMirror) recheckAfter() time.Duration {
	if m.RecheckAfter > 0 {
		return m.RecheckAfter
	}
	return LogoMirrorRecheckAfter
}

func (m *LogoMirror) pause() time.Duration {
	if m.Pause > 0 {
		return m.Pause
	}
	return LogoMirrorPause
}
