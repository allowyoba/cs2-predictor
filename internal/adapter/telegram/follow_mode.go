package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/subscription"
	"github.com/google/uuid"
	"strings"
)

func (h *UpdateHandler) followModeLabel(sub subscription.TargetSubscription, settings chat.Settings) string {
	key := "follow.offer_and_matches"
	if sub.Mode == subscription.MatchesOnly {
		key = "follow.matches_only"
	}
	return h.Texts.Get(key, settings.Locale)
}
func (h *UpdateHandler) toggleFollowMode(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	parts := strings.Split(strings.TrimPrefix(data, "tmode:"), ":")
	if len(parts) != 2 {
		return false, newValidationError("invalid follow mode")
	}
	kind := subscription.TargetTeam
	if parts[0] == "P" {
		kind = subscription.TargetPlayer
	} else if parts[0] != "T" {
		return false, newValidationError("invalid target kind")
	}
	id, err := uuid.Parse(parts[1])
	if err != nil {
		return false, newValidationError("invalid target id")
	}
	subs, err := h.Targets.TargetSubscriptions(ctx, settings.ChatID)
	if err != nil {
		return false, err
	}
	for _, sub := range subs {
		if sub.Kind != kind || sub.TargetID != id.String() {
			continue
		}
		if sub.OffersTournaments() {
			sub.Mode = subscription.MatchesOnly
		} else {
			sub.Mode = subscription.OfferAndMatches
		}
		if _, err := h.Targets.SubscribeTarget(ctx, sub); err != nil {
			return false, err
		}
		h.logAdminAction(ctx, settings.ChatID, &cb.From, "follow_mode", sub.TargetName+": "+h.followModeLabel(sub, settings))
		if err := h.toast(ctx, cb.ID, h.followModeLabel(sub, settings)); err != nil {
			return false, err
		}
		return true, h.targetsMine(ctx, target, settings)
	}
	return false, h.targetsMine(ctx, target, settings)
}
