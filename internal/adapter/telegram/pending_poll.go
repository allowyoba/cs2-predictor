package telegram

import (
	"context"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type pendingPollReader interface {
	PendingPolls(context.Context, common.UserID, time.Time, int) ([]scoring.PendingPoll, error)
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
			return bold(escapeHTML(dashboardName(poll.First, 21)+" — "+dashboardName(poll.Second, 21))) + "\n" + escapeHTML(dashboardName(poll.ChatTitle, 50)) + "\n" + h.Texts.Get("private.vote_before", locale, deadline), link
		}
	}
	return "", ""
}
