package telegram

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/platform/common"
)

type matchDeliveryReader interface {
	MatchDelivery(ctx context.Context, chatID common.ChatID, matchID common.MatchID) ([]common.MatchDelivery, error)
}

func (h *UpdateHandler) matchDiagnostics(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode, argument string) error {
	settings, managed, err := h.currentManagedChat(ctx, userID)
	if err != nil {
		return err
	}
	if !managed {
		common.DenyNavigation(ctx)
		return h.respond(ctx, target, h.Texts.Get("error.forbidden", locale), nil)
	}
	reader, ok := h.DeadLetters.(matchDeliveryReader)
	id, err := uuid.Parse(argument)
	if err != nil || !ok {
		return h.respond(ctx, target, h.Texts.Get("match_diagnostics.usage", locale), nil)
	}
	matchID := common.MatchID{Value: id}
	polls, err := reader.MatchDelivery(ctx, settings.ChatID, matchID)
	if err != nil {
		return err
	}
	if len(polls) == 0 {
		return h.respond(ctx, target, h.Texts.Get("match_diagnostics.empty", locale), nil)
	}
	lines := make([]string, 0, len(polls))
	for _, poll := range polls {
		starts, retry := "—", "—"
		if poll.ScheduledAt != nil {
			starts = poll.ScheduledAt.UTC().Format(time.RFC3339)
		}
		if poll.RetryAt != nil {
			retry = poll.RetryAt.UTC().Format(time.RFC3339)
		}
		state := h.Texts.Get("match_diagnostics.unpublished", locale)
		if poll.Published {
			state = h.Texts.Get("match_diagnostics.published", locale)
		}
		line := h.Texts.Get("match_diagnostics.state", locale, starts, poll.ClosesAt.UTC().Format(time.RFC3339), escapeHTML(poll.Status), state, retry)
		if poll.LastError != "" && h.isRootTeamMatchOperator(userID) {
			line += "\n" + escapeHTML(common.FailureCategory(poll.LastError))
		} else if poll.Failed {
			line += "\n" + h.Texts.Get("match_diagnostics.delivery_failed", locale)
		}
		lines = append(lines, line)
	}
	return h.respond(ctx, target, fmt.Sprintf("%s\n\n%s", code(id.String()), strings.Join(lines, "\n\n")), nil)
}
