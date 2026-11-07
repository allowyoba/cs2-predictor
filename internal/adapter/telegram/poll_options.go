package telegram

import (
	"context"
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
		if motion && !nativeMP4 {
			return nil
		}
		if motion {
			kind = "animation"
		}
		mediaURL, err := pollCardURL(g.MediaBaseURL, poll.MatchID, zone, locale, motion)
		if err != nil {
			return nil
		}
		payload["media"] = map[string]any{"type": kind, "media": mediaURL}
	}
	return nil
}
