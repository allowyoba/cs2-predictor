package httpapi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func matchCardHandler(catalog competition.Catalog, logosOpt ...MiniAppLogos) http.Handler {
	var logos MiniAppLogos
	if len(logosOpt) > 0 {
		logos = logosOpt[0]
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if catalog == nil {
			http.Error(w, "cards unavailable", http.StatusServiceUnavailable)
			return
		}
		parsed, parseErr := uuid.Parse(r.PathValue("id"))
		id := common.MatchID{Value: parsed}
		if parseErr != nil {
			http.NotFound(w, r)
			return
		}
		match, err := catalog.FindMatch(r.Context(), id)
		if err != nil {
			http.Error(w, "card unavailable", http.StatusInternalServerError)
			return
		}
		if match == nil || match.FirstTeam == nil || match.SecondTeam == nil {
			http.NotFound(w, r)
			return
		}
		event, err := catalog.FindEvent(r.Context(), match.EventID)
		if err != nil || event == nil {
			http.NotFound(w, r)
			return
		}
		firstLogo := cachedCardLogo(r, logos, match.FirstTeam.ID)
		secondLogo := cachedCardLogo(r, logos, match.SecondTeam.ID)
		scene := publicMatchScene(r, match, event, firstLogo, secondLogo)
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		motion := r.URL.Query().Get("motion") == "1"
		media, err := matchcard.DefaultRenderer.Render(ctx, scene, motion)
		if err != nil && motion && ctx.Err() == nil {
			media, err = matchcard.DefaultRenderer.Render(ctx, scene, false)
		}
		if err != nil {
			http.Error(w, "card unavailable", http.StatusInternalServerError)
			return
		}
		// Reschedules and corrected scores keep the same match URL.
		digest := fmt.Sprintf("%x", sha256.Sum256(media.Data))
		servePublicImage(w, r, media.MIME, digest, "public, no-cache", media.Data)
	})
}

func publicMatchScene(r *http.Request, match *competition.Match, event *competition.Event, firstLogo, secondLogo matchcard.Logo) matchcard.Scene {
	return matchcard.MatchScene(*match, *event, chat.ZoneOrDefault(r.URL.Query().Get("tz")), r.URL.Query().Get("lang") == "en", firstLogo, secondLogo)
}

func cachedCardLogo(r *http.Request, logos MiniAppLogos, id common.TeamID) matchcard.Logo {
	if logos == nil {
		return matchcard.Logo{}
	}
	for _, source := range []enrichment.Source{"PANDASCORE", enrichment.SourceHLTV} {
		cached, err := logos.FindLogo(r.Context(), id, source)
		if err != nil || cached == nil {
			continue
		}
		logo := matchcard.DecodeLogo(cached.Bytes, cached.IsLight)
		if logo.Image != nil {
			return logo
		}
	}
	return matchcard.Logo{}
}
