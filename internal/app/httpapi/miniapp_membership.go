package httpapi

import (
	"context"

	"cs2predictor/internal/platform/common"
	"golang.org/x/sync/errgroup"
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
	if err != nil || !member {
		return nil, err
	}
	return selected, nil
}

// Each chat is checked once per request. Never reuse grants across launches.
func memberChats(ctx context.Context, user common.UserID, ids []common.ChatID, authz MiniAppAuthorizer) (map[common.ChatID]bool, error) {
	index := make(map[common.ChatID]int)
	for _, id := range ids {
		if _, ok := index[id]; !ok {
			index[id] = len(index)
		}
	}
	allowed := make([]bool, len(index))
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for id, i := range index {
		group.Go(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			current, err := memberChat(ctx, user, &id, authz)
			allowed[i] = err == nil && current != nil
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	result := make(map[common.ChatID]bool, len(index))
	for id, i := range index {
		result[id] = allowed[i]
	}
	return result, nil
}
