package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

// Crests are served from here, from bytes this bot fetched once, so no
// viewer's browser ever talks to HLTV or PandaScore — see
// enrichment.TeamLogoCache.

// MiniAppLogos is the read behind the image endpoint.
type MiniAppLogos interface {
	FindLogo(ctx context.Context, teamID common.TeamID, source enrichment.Source) (*enrichment.TeamLogo, error)
	LogoMetadata(context.Context, []common.TeamID) (map[common.TeamID]map[enrichment.Source]enrichment.TeamLogoMetadata, error)
	FindGameLogo(ctx context.Context, game competition.GameCode) (*enrichment.GameLogo, error)
	GameLogoDigests(ctx context.Context) (map[competition.GameCode]string, error)
}

// logoHandler serves GET /api/miniapp/v1/teams/{id}/logo?src=<hltv|provider>.
//
// Public, like the teams list it belongs to: a crest is a picture of a
// logo, not somebody's data, and putting it behind a signed launch would
// mean the page couldn't use a plain <img> tag.
func logoHandler(logos MiniAppLogos) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if logos == nil {
			http.Error(w, "crest cache is not configured", http.StatusServiceUnavailable)
			return
		}
		raw := r.PathValue("id")
		parsed, err := uuid.Parse(raw)
		if err != nil {
			http.Error(w, "invalid team id", http.StatusBadRequest)
			return
		}
		source := enrichment.Source("PANDASCORE")
		if strings.EqualFold(r.URL.Query().Get("src"), "hltv") {
			source = enrichment.SourceHLTV
		}

		logo, err := logos.FindLogo(r.Context(), common.TeamID{Value: parsed}, source)
		if err != nil {
			http.Error(w, "crest lookup failed", http.StatusInternalServerError)
			return
		}
		if logo == nil {
			// The app draws initials for a team with no crest, which is
			// already its behaviour for teams nobody published one for.
			http.NotFound(w, r)
			return
		}

		serveLogoImage(w, r, logo.ContentType, logo.Digest, logo.Bytes)
	})
}

// gameLogoHandler serves GET /api/miniapp/v1/games/{code}/logo.
//
// Public, with immutable caching for the current digest.
func gameLogoHandler(logos MiniAppLogos) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if logos == nil {
			http.Error(w, "logo cache is not configured", http.StatusServiceUnavailable)
			return
		}
		game, ok := parseGame(r.PathValue("code"))
		if !ok {
			http.Error(w, "unknown game", http.StatusBadRequest)
			return
		}
		logo, err := logos.FindGameLogo(r.Context(), game)
		if err != nil {
			http.Error(w, "logo lookup failed", http.StatusInternalServerError)
			return
		}
		if logo == nil {
			// The app names the game in words when there is no picture,
			// which is what it did before any of these were mirrored.
			http.NotFound(w, r)
			return
		}
		serveLogoImage(w, r, logo.ContentType, logo.Digest, logo.Bytes)
	})
}

func serveLogoImage(w http.ResponseWriter, r *http.Request, contentType, digest string, data []byte) {
	cacheControl := "public, no-cache"
	// Older URLs still resolve, but their bytes must be revalidated.
	if digest != "" && r.URL.Query().Get("v") == digest {
		cacheControl = "public, max-age=31536000, immutable"
	}
	servePublicImage(w, r, contentType, digest, cacheControl, data)
}

func servePublicImage(w http.ResponseWriter, r *http.Request, contentType, digest, cacheControl string, data []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	if digest != "" {
		w.Header().Set("ETag", `"`+digest+`"`)
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

// Change the cache key so previously cached images pick up the isolation headers.
const imagePolicyQuery = "&policy=1"

// gameLogoURL is the address the app renders for one game's logo, or ""
// when nothing has been mirrored for it yet.
func gameLogoURL(game competition.GameCode, digest string) string {
	if digest == "" {
		return ""
	}
	return "/api/miniapp/v1/games/" + strings.ToLower(string(game)) + "/logo?v=" + digest + imagePolicyQuery
}

// logoURL is the address the app renders for one team's crest, or "" when
// nothing has been mirrored yet. The digest is a query parameter rather
// than part of the path so the route stays one pattern.
func logoURL(teamID common.TeamID, source enrichment.Source, digest string) string {
	if digest == "" {
		return ""
	}
	src := "provider"
	if source == enrichment.SourceHLTV {
		src = "hltv"
	}
	return "/api/miniapp/v1/teams/" + teamID.Value.String() + "/logo?src=" + src + "&v=" + digest + imagePolicyQuery
}
