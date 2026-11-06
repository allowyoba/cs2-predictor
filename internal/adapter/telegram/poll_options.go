package telegram

import (
	"context"
	"net/url"
	"strings"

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
		base.RawQuery, base.Fragment = "", ""
		payload["media"] = map[string]any{"type": "photo", "media": base.String()}
	}
	return nil
}
