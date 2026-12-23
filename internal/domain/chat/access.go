package chat

import (
	"context"
	"errors"
	"sync"

	"golang.org/x/sync/errgroup"

	"cs2predictor/internal/platform/common"
)

// A bot without access cannot verify a member. Transient errors must still reach the caller.
func IsAccessDenied(err error) bool {
	var removed interface{ IsBotRemovedFromChat() bool }
	return errors.Is(err, ErrAccessDenied) || (errors.As(err, &removed) && removed.IsBotRemovedFromChat())
}

type AccessCheck func(context.Context, common.ChatID) (bool, error)

// CheckAccess deduplicates live checks within one request. Never cache grants between requests.
func CheckAccess(ctx context.Context, ids []common.ChatID, check AccessCheck) (map[common.ChatID]bool, error) {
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
			ok, err := check(ctx, id)
			if IsAccessDenied(err) {
				return nil
			}
			allowed[i] = err == nil && ok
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

type ManagedChatIndex interface {
	ManagedChatSummaries(context.Context, common.UserID) ([]ManagedChatSummary, error)
}

// The index only records past access. Keep its display order after checking current rights.
func CheckedManagedChats(ctx context.Context, store ManagedChatIndex, user common.UserID, check AccessCheck) ([]ManagedChatSummary, error) {
	if check == nil || user.Value <= 0 {
		return nil, nil
	}
	groups, err := store.ManagedChatSummaries(ctx, user)
	if err != nil {
		return nil, err
	}
	ids := make([]common.ChatID, 0, len(groups))
	for _, group := range groups {
		if group.ChatID.Value < 0 {
			ids = append(ids, group.ChatID)
		}
	}
	allowed, err := CheckAccess(ctx, ids, check)
	if err != nil {
		return nil, err
	}
	visible := make([]ManagedChatSummary, 0, len(ids))
	for _, group := range groups {
		if allowed[group.ChatID] {
			visible = append(visible, group)
			delete(allowed, group.ChatID)
		}
	}
	return visible, nil
}

func (role MemberRole) isMember() bool {
	return role != "" && role != RoleLeft && role != RoleKicked
}

type membershipKey struct{}
type menuMembership struct {
	auth    *AuthorizationService
	user    common.UserID
	members sync.Map
}

// WithMenuMembership shares only the membership bit from a live manager check
// with the same person's day summary. Permission checks always fetch a fresh role.
func (s *AuthorizationService) WithMenuMembership(ctx context.Context, user common.UserID) context.Context {
	return context.WithValue(ctx, membershipKey{}, &menuMembership{auth: s, user: user})
}

func (s *AuthorizationService) menuMembership(ctx context.Context, user common.UserID) *menuMembership {
	view, _ := ctx.Value(membershipKey{}).(*menuMembership)
	if view != nil && view.auth == s && view.user == user {
		return view
	}
	return nil
}
