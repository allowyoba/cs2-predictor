package httpapi

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/enrichment"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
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
		media, err := matchcard.DefaultRenderer.Render(ctx, scene, r.URL.Query().Get("motion") == "1")
		if err != nil {
			http.Error(w, "card unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", media.MIME)
		w.Header().Set("Cache-Control", "public, max-age=300")
		_, _ = w.Write(media.Data)
	})
}

func publicMatchScene(r *http.Request, match *competition.Match, event *competition.Event, firstLogo, secondLogo matchcard.Logo) matchcard.Scene {
	zone := chat.ZoneOrDefault(r.URL.Query().Get("tz"))
	scene := matchcard.Scene{Kind: "match", Header: event.Name + " · " + string(event.Game), First: match.FirstTeam.Name, Second: match.SecondTeam.Name, Detail: match.Format.Label(), FirstLogo: firstLogo, SecondLogo: secondLogo, LogoVersion: firstLogo.Key + ":" + secondLogo.Key}
	if match.ScheduledAt != nil {
		scene.Footer = match.ScheduledAt.In(zone).Format("02.01 · 15:04")
		_, offset := match.ScheduledAt.In(zone).Zone()
		scene.Detail += " · UTC" + zoneOffset(offset)
	}
	scene.English = r.URL.Query().Get("lang") == "en"
	if match.Score != nil && (match.Status == competition.MatchFinished || match.Status == competition.MatchForfeit) {
		scene.Kind = "result"
		scene.Score = fmt.Sprintf("%d : %d", match.Score.First, match.Score.Second)
		scene.Footer = "Матч завершён"
		if scene.English {
			scene.Footer = "Match finished"
		}
		if match.Score.First > match.Score.Second {
			scene.Winner = 1
		} else if match.Score.Second > match.Score.First {
			scene.Winner = 2
		}
	}
	return scene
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

func zoneOffset(seconds int) string {
	sign := "+"
	if seconds < 0 {
		sign = "-"
		seconds = -seconds
	}
	return fmt.Sprintf("%s%02d:%02d", sign, seconds/3600, seconds%3600/60)
}
