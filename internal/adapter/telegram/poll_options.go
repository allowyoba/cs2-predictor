package telegram

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
)

func (g *PollGateway) pollOptions(ctx context.Context, poll prediction.Poll, payload map[string]any) error {
	switches, ok := g.chats.(common.NotifySwitchboard)
	if !ok {
		return nil
	}
	hidden, err := switches.NotifyEnabled(ctx, common.ScopeChat, poll.ChatID.Value, string(common.ChatHidePollResults))
	if err != nil {
		return err
	}
	media, err := switches.NotifyEnabled(ctx, common.ScopeChat, poll.ChatID.Value, string(common.ChatPollMedia))
	if err != nil {
		return err
	}
	if hidden {
		payload["hide_results_until_closes"] = true
	}
	if media && strings.TrimSpace(g.MediaBaseURL) != "" {
		zone := chat.DefaultTimezone
		locale := common.LocaleRU
		if settings, err := g.chats.Find(ctx, poll.ChatID); err != nil {
			return err
		} else if settings != nil {
			zone = settings.Timezone
			locale = settings.Locale
		}
		motion, err := switches.NotifyEnabled(ctx, common.ScopeChat, poll.ChatID.Value, string(common.ChatWidgetMotion))
		if err != nil {
			return err
		}
		kind := "photo"
		nativeMP4, err := switches.NotifyEnabled(ctx, common.ScopeChat, poll.ChatID.Value, string(common.ChatPollMP4))
		if err != nil {
			return err
		}
		if motion {
			kind = "animation"
		}
		mediaURL, err := pollCardURL(g.MediaBaseURL, poll.MatchID, zone, locale, motion)
		if err != nil {
			return nil
		}
		if motion && !nativeMP4 {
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
