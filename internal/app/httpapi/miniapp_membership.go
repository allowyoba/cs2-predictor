package httpapi

import (
	"context"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type miniAppMembership interface {
	IsMember(context.Context, common.ChatID, common.UserID) (bool, error)
}

func memberChat(ctx context.Context, userID common.UserID, selected *common.ChatID, authz MiniAppAuthorizer) (*common.ChatID, error) {
	if selected == nil || selected.Value == userID.Value {
		return &common.ChatID{Value: userID.Value}, nil
	}
	membership, ok := authz.(miniAppMembership)
	if !ok || selected.Value >= 0 {
		return nil, nil
	}
	member, err := membership.IsMember(ctx, *selected, userID)
	if chat.IsAccessDenied(err) {
		return nil, nil
	}
	if err != nil || !member {
		return nil, err
	}
	return selected, nil
}

func memberChats(ctx context.Context, user common.UserID, ids []common.ChatID, authz MiniAppAuthorizer) (map[common.ChatID]bool, error) {
	return chat.CheckAccess(ctx, ids, func(ctx context.Context, id common.ChatID) (bool, error) {
		current, err := memberChat(ctx, user, &id, authz)
		return current != nil, err
	})
}
