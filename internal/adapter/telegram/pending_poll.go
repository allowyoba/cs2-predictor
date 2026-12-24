package telegram

import (
	"context"
	"time"

	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

type pendingPollReader interface {
	PendingPolls(context.Context, common.UserID, time.Time, int) ([]scoring.PendingPoll, error)
}

func (h *UpdateHandler) personalLanding(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, title string, rows [][]InlineButton) error {
	if target.chatID.Value == user.Value && user.Value > 0 {
		if _, ok := h.Scoring.(scoring.PlayerDayReader); ok {
			limited, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
			view, err := h.playerView(limited, user, common.ChatID{}, 0, false)
			cancel()
			switch {
			case err != nil:
				title += "\n\n" + h.Texts.Get("day.retry", locale)
			case view == nil:
				title += "\n\n" + h.Texts.Get("day.start", locale)
			default:
				summary, actions := h.playerContent(view, locale, false)
				title += "\n\n" + summary
				rows = append(actions, rows...)
			}
		} else if text, link := h.pendingPollLink(ctx, user, locale); link != "" {
			title += "\n\n" + text
			rows = append([][]InlineButton{{primaryLink(h.Texts.Get("day.vote", locale), link)}}, rows...)
		}
	}
	return h.respond(ctx, target, title, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) pendingPollLink(ctx context.Context, user common.UserID, locale common.LocaleCode) (string, string) {
	reader, ok := h.Scoring.(pendingPollReader)
	if !ok || h.Authorization == nil {
		return "", ""
	}
	// A slow membership lookup must not block the rest of the menu.
	ctx, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer cancel()
	const maxChats = 4
	candidates, err := reader.PendingPolls(ctx, user, h.Clock.Now(), maxChats)
	if err != nil {
		return "", ""
	}
	for _, candidate := range candidates {
		if !h.Clock.Now().Before(candidate.ClosesAt) || common.TelegramMessageURL(candidate.ChatID.Value, &candidate.MessageID, candidate.TopicID) == "" {
			continue
		}
		member, err := h.Authorization.IsMember(ctx, candidate.ChatID, user)
		if err != nil || !member {
			continue
		}
		latest, err := reader.PendingPolls(ctx, user, h.Clock.Now(), maxChats)
		if err != nil || ctx.Err() != nil {
			return "", ""
		}
		for _, poll := range latest {
			if poll.ChatID != candidate.ChatID || !h.Clock.Now().Before(poll.ClosesAt) {
				continue
			}
			link := common.TelegramMessageURL(poll.ChatID.Value, &poll.MessageID, poll.TopicID)
			if link == "" {
				continue
			}
			deadline := nativeTime(poll.ClosesAt, poll.ClosesAt.UTC().Format("02.01 15:04 UTC"))
			return bold(escapeHTML(poll.First+" — "+poll.Second)) + "\n" + escapeHTML(poll.ChatTitle) + "\n" + h.Texts.Get("private.vote_before", locale, deadline), link
		}
	}
	return "", ""
}
