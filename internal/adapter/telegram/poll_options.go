package telegram

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
)

func (g *PollGateway) pollOptions(ctx context.Context, poll prediction.Poll, payload map[string]any) error {
	prefs, err := g.pollPreferences(ctx, poll.ChatID)
	if err != nil {
		return err
	}
	return g.pollOptionsForMatch(ctx, poll, payload, nil, nil, prefs, nil)
}

func (g *PollGateway) pollPreferences(ctx context.Context, id common.ChatID) (map[string]bool, error) {
	switches, ok := g.chats.(common.NotifySwitchboard)
	if !ok {
		return nil, nil
	}
	prefs, err := switches.NotifySettings(ctx, common.ScopeChat, id.Value)
	if prefs == nil && err == nil {
		prefs = map[string]bool{}
	}
	return prefs, err
}

func (g *PollGateway) pollOptionsForMatch(ctx context.Context, poll prediction.Poll, payload map[string]any, match *competition.Match, event *competition.Event, prefs map[string]bool, stored *chat.Settings) error {
	if prefs == nil {
		return nil
	}
	if prefs[string(common.ChatHidePollResults)] {
		payload["hide_results_until_closes"] = true
	}
	mode, err := configuredPollMedia(ctx, g.chats, poll.ChatID, prefs)
	if err != nil {
		return err
	}
	if mode != "NONE" {
		motion := mode == "ANIMATION"
		if stored == nil {
			settings, err := g.pollPresentation(ctx, poll.ChatID)
			if err != nil {
				return err
			}
			stored = &settings
		}
		zone, locale := stored.Timezone, stored.Locale
		if g.Cards != nil && match != nil && event != nil {
			scene := matchcard.MatchScene(*match, *event, chat.ZoneOrDefault(zone), locale.Language() == "en", g.Cards.logo(ctx, match.FirstTeam.ID.Value.String()), g.Cards.logo(ctx, match.SecondTeam.ID.Value.String()))
			return g.Cards.attachScene(ctx, payload, scene, motion)
		}
		kind := "photo"
		mediaURL, err := pollCardURL(g.MediaBaseURL, poll.MatchID, zone, locale, motion)
		if err != nil {
			return nil
		}
		if motion {
			kind, mediaURL = g.attachPollGIF(ctx, payload, mediaURL)
		}
		payload["media"] = map[string]any{"type": kind, "media": mediaURL}
	}
	return nil
}

func (g *PollGateway) attachPollGIF(ctx context.Context, payload map[string]any, mediaURL string) (string, string) {
	gif, err := g.pollGIF(ctx, mediaURL)
	if err == nil {
		payload["poll_card"] = gif
		return "animation", "attach://poll_card"
	}
	// A still card keeps the poll usable when rendering is unavailable.
	return "photo", strings.Replace(mediaURL, "motion=1", "motion=0", 1)
}

func (g *PollGateway) pollGIF(ctx context.Context, mediaURL string) (inputFile, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return inputFile{}, err
	}
	resp, err := g.client.httpClient.Do(req)
	if err != nil {
		return inputFile{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	const maxGIF = 10 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxGIF+1))
	if err != nil {
		return inputFile{}, err
	}
	if resp.StatusCode != http.StatusOK || len(data) > maxGIF || len(data) < 6 || (string(data[:6]) != "GIF89a" && string(data[:6]) != "GIF87a") {
		return inputFile{}, fmt.Errorf("poll card is not a valid GIF response")
	}
	return inputFile{Name: "poll-card.gif", Data: data}, nil
}

func (m *CardManager) attachScene(ctx context.Context, payload map[string]any, scene matchcard.Scene, motion bool) error {
	renderCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	media, err := matchcard.DefaultRenderer.Render(renderCtx, scene, motion)
	if err != nil && motion {
		media, err = matchcard.DefaultRenderer.Render(ctx, scene, false)
	}
	if err != nil {
		if m.Log != nil {
			m.Log.WarnContext(ctx, "poll card unavailable", "error", err)
		}
		return nil
	}
	if media.MIME == "image/gif" {
		payload["_still_scene"] = scene
	}
	return m.attachPollMedia(ctx, payload, media)
}

func (g *PollGateway) pollPresentation(ctx context.Context, id common.ChatID) (chat.Settings, error) {
	settings := chat.Settings{Timezone: chat.DefaultTimezone, Locale: common.LocaleRU}
	found, err := g.chats.Find(ctx, id)
	if err != nil {
		return settings, err
	}
	if found != nil {
		settings = *found
	}
	return settings, nil
}

func configuredPollMedia(ctx context.Context, source any, id common.ChatID, prefs map[string]bool) (string, error) {
	if modes, ok := source.(interface {
		PollMediaMode(context.Context, common.ChatID) (string, error)
	}); ok {
		return modes.PollMediaMode(ctx, id)
	}
	if !common.ChatNotificationEnabled(prefs, common.ChatPollMedia) {
		return "NONE", nil
	}
	if prefs[string(common.ChatWidgetMotion)] && prefs[string(common.ChatPollMedia)] {
		return "ANIMATION", nil
	}
	return "PHOTO", nil
}
