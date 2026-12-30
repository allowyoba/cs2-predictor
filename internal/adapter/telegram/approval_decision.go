package telegram

import (
	"context"
	"slices"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// A confirmation DM may arrive while another group's panel is open.
func approvalScopeMatches(ctx context.Context, cb *CallbackQuery, id common.ChatID) bool {
	if cb.Message == nil || cb.From.ID <= 0 || id.Value >= 0 {
		return false
	}
	if explicit := callbackScopeFrom(ctx).chatID; explicit != nil && *explicit != id {
		return false
	}
	if view := surfaceFrom(ctx); view != nil && view.managedChat != nil && *view.managedChat != id {
		return false
	}
	if cb.Message.Chat.Type == "private" {
		return cb.Message.Chat.ID == cb.From.ID
	}
	return cb.Message.Chat.ID == id.Value
}

func validApproval(p *chat.PendingApproval) bool {
	if p.RequestedBy.Value <= 0 || p.ChatID.Value >= 0 {
		return false
	}
	switch p.Kind {
	case chat.ApprovalUnsubscribe:
		return p.EventID != nil
	case chat.ApprovalDisableGame:
		return p.EventID == nil && slices.Contains(competition.Games, competition.GameCode(p.Subject))
	default:
		return false
	}
}

// Check both people again on delivery and on use. A role can change during the 24h window.
func checkApprovalParties(ctx context.Context, auth *chat.AuthorizationService, p chat.PendingApproval, actor common.UserID) error {
	permission := p.Kind.Permission()
	if !chat.ValidPermission(permission) || actor.Value <= 0 {
		return chat.ErrAccessDenied
	}
	if err := auth.RequirePermission(ctx, p.ChatID, actor, permission); err != nil {
		return err
	}
	if actor != p.RequestedBy {
		return auth.RequirePermission(ctx, p.ChatID, p.RequestedBy, permission)
	}
	return nil
}

func (h *UpdateHandler) pendingAction(ctx context.Context, cb *CallbackQuery, token string) (*chat.PendingApproval, *chat.Settings, error) {
	id, err := common.ParseRequestID(token)
	if err != nil {
		return nil, nil, newValidationError("invalid approval id")
	}
	p, err := h.PendingApprovals.Find(ctx, id)
	if err != nil || p == nil || p.Expired(h.Clock.Now()) || !validApproval(p) {
		return nil, nil, err
	}
	if !approvalScopeMatches(ctx, cb, p.ChatID) {
		return nil, nil, chat.ErrAccessDenied
	}
	settings, err := h.Chats.Find(ctx, p.ChatID)
	if err != nil || settings == nil || !settings.Active {
		return nil, nil, err
	}
	actor := common.UserID{Value: cb.From.ID}
	if err := checkApprovalParties(ctx, h.Authorization, *p, actor); err != nil {
		h.recordAdminAction("require_permission", "denied")
		return nil, nil, err
	}
	h.recordManaged(ctx, p.ChatID, actor)
	return p, settings, nil
}

func (h *UpdateHandler) expiredApproval(ctx context.Context, cb *CallbackQuery) (bool, error) {
	common.InvalidateNavigation(ctx)
	return true, h.toast(ctx, cb.ID, h.Texts.Get("events.unsubscribe_expired", h.userLocale(ctx, common.UserID{Value: cb.From.ID})))
}

func approvalTargetCurrent(ctx context.Context, subs subscription.Repository, p chat.PendingApproval, current chat.Settings) (bool, error) {
	switch p.Kind {
	case chat.ApprovalDisableGame:
		return current.GameEnabled(competition.GameCode(p.Subject)), nil
	case chat.ApprovalUnsubscribe:
		sub, err := currentSubscription(ctx, subs, p.ChatID, *p.EventID)
		return sub != nil && !sub.SubscribedAt.After(p.CreatedAt), err
	default:
		return false, chat.ErrAccessDenied
	}
}

// Claim the decision and apply it under one row lock. Notify only after commit.
func (h *UpdateHandler) decideApproval(ctx context.Context, p chat.PendingApproval, approve bool) (*chat.Settings, error) {
	var result *chat.Settings
	err := h.withActiveGroup(ctx, p.ChatID, func(txCtx context.Context, current chat.Settings) error {
		won, err := h.PendingApprovals.Resolve(txCtx, p.ID, h.Clock.Now())
		if err != nil || !won {
			return err
		}
		if approve {
			switch p.Kind {
			case chat.ApprovalDisableGame:
				code := competition.GameCode(p.Subject)
				if !current.GameEnabled(code) {
					return nil
				}
				current.EnabledGames = updateGameList(current.EnabledGames, code, false)
				if err := h.Chats.SetEnabledGames(txCtx, p.ChatID, current.EnabledGames); err != nil {
					return err
				}
			case chat.ApprovalUnsubscribe:
				removed, err := h.Subscriptions.UnsubscribeIfCurrent(txCtx, p.ChatID, *p.EventID, p.CreatedAt)
				if err != nil || !removed {
					return err
				}
			default:
				return chat.ErrAccessDenied
			}
		}
		result = &current
		return nil
	})
	return result, err
}
