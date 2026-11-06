package telegram

import (
	"context"
	"net/url"
	"strings"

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
		base, err := url.Parse(g.MediaBaseURL)
		if err != nil || base.Scheme != "https" || base.Host == "" {
			return nil
		}
		base.Path = "/api/miniapp/v1/matches/" + poll.MatchID.Value.String() + "/card"
		params := url.Values{"v": {"3"}}
		if settings, err := g.chats.Find(ctx, poll.ChatID); err != nil {
			return err
		} else if settings != nil {
			params.Set("tz", chat.ZoneOrDefault(settings.Timezone).String())
			if settings.Locale.Language() == "en" {
				params.Set("lang", "en")
			}
		} else {
			params.Set("tz", chat.DefaultTimezone)
		}
		motion, err := switches.NotifyEnabled(ctx, common.ScopeChat, poll.ChatID.Value, string(common.ChatWidgetMotion))
		if err != nil {
			return err
		}
		kind := "photo"
		if motion {
			params.Set("motion", "1")
			kind = "animation"
		}
		base.RawQuery, base.Fragment = params.Encode(), ""
		payload["media"] = map[string]any{"type": kind, "media": base.String()}
	}
	return nil
}
