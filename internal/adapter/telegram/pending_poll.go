package telegram

import (
	"context"
	"time"

	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

type pendingPollReader interface {
	NextPendingPoll(context.Context, common.UserID, time.Time) (*scoring.PendingPoll, error)
}

func (h *UpdateHandler) personalLanding(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, title string, rows [][]InlineButton) error {
	if target.chatID.Value == user.Value && user.Value > 0 {
		if text, link := h.pendingPollLink(ctx, user, locale); link != "" {
			title += "\n\n" + text
			rows = append([][]InlineButton{{urlButton(h.Texts.Get("upcoming.vote", locale), link)}}, rows...)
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
	poll, err := reader.NextPendingPoll(ctx, user, h.Clock.Now())
	if err != nil || poll == nil {
		return "", ""
	}
	link := common.TelegramMessageURL(poll.ChatID.Value, &poll.MessageID, poll.TopicID)
	if link == "" {
		return "", ""
	}
	member, err := h.Authorization.IsMember(ctx, poll.ChatID, user)
	if err != nil || !member || !h.Clock.Now().Before(poll.ClosesAt) {
		return "", ""
	}
	deadline := nativeTime(poll.ClosesAt, poll.ClosesAt.UTC().Format("02.01 15:04 UTC"))
	return bold(escapeHTML(poll.First+" — "+poll.Second)) + "\n" + escapeHTML(poll.ChatTitle) + "\n" + h.Texts.Get("private.vote_before", locale, deadline), link
}
