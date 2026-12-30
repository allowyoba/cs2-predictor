package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"cybersport-predictor/internal/platform/common"
)

type accessIndex []ManagedChatSummary

func (a accessIndex) ManagedChatSummaries(context.Context, common.UserID) ([]ManagedChatSummary, error) {
	return a, nil
}

type removedFromGroup struct{}

func (removedFromGroup) Error() string              { return "unavailable" }
func (removedFromGroup) IsBotRemovedFromChat() bool { return true }

func TestManagedGroupsCheckOncePerRequestAndPreserveDisplayOrder(t *testing.T) {
	user := common.UserID{Value: 1}
	var index accessIndex
	for _, id := range []int64{-5, -2, 1, -1, -5, 0, -3, -4} {
		index = append(index, ManagedChatSummary{ChatID: common.ChatID{Value: id}})
	}
	var mu sync.Mutex
	calls := map[int64]int{}
	check := func(_ context.Context, id common.ChatID) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		calls[id.Value]++
		switch id.Value {
		case -2:
			return false, fmt.Errorf("read role: %w", removedFromGroup{})
		case -3:
			return false, ErrAccessDenied
		case -4:
			return false, nil
		default:
			return true, nil
		}
	}
	for i := 1; i <= 2; i++ {
		groups, err := CheckedManagedChats(t.Context(), index, user, check)
		if err != nil || !slices.Equal(groups, []ManagedChatSummary{index[0], index[3]}) {
			t.Fatal("incorrect groups or order")
		}
		if len(calls) != 5 {
			t.Fatal("checked private or malformed group")
		}
		for _, n := range calls {
			if n != i {
				t.Fatal("check was repeated or cached between requests")
			}
		}
	}
	if groups, err := CheckedManagedChats(t.Context(), index, user, nil); err != nil || len(groups) != 0 {
		t.Fatal("missing policy exposed group")
	}
}

func TestCheckAccessRejectsPartialResultsAndCancelledReads(t *testing.T) {
	ids := []common.ChatID{{Value: -1}, {Value: -2}}
	failure := errors.New("temporary role lookup failure")
	result, err := CheckAccess(t.Context(), ids, func(_ context.Context, id common.ChatID) (bool, error) {
		if id == ids[1] {
			return true, failure
		}
		return true, nil
	})
	if !errors.Is(err, failure) || result != nil {
		t.Fatal("returned partial grants")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err = CheckAccess(ctx, ids, func(context.Context, common.ChatID) (bool, error) {
		t.Error("called cancelled check")
		return true, nil
	})
	if !errors.Is(err, context.Canceled) || result != nil {
		t.Fatal("missed cancellation")
	}
}

type changingRole struct {
	role MemberRole
	err  error
}

func (g *changingRole) Role(context.Context, common.ChatID, common.UserID) (MemberRole, error) {
	return g.role, g.err
}

func TestMenuMembershipIsBoundToOneReadOnlyView(t *testing.T) {
	id, user := common.ChatID{Value: -1}, common.UserID{Value: 42}
	gateway := &changingRole{role: RoleOwner}
	auth := NewAuthorizationService(fakeRepo{}, gateway)
	ctx := auth.WithMenuMembership(t.Context(), user)
	if ok, err := auth.CanManage(ctx, id, user); err != nil || !ok {
		t.Fatal("missing initial role")
	}
	gateway.role = RoleLeft
	if ok, err := auth.IsMember(ctx, id, user); err != nil || !ok {
		t.Fatal("lost proof on same read")
	}
	if ok, err := auth.IsMember(ctx, id, common.UserID{Value: 43}); err != nil || ok {
		t.Fatal("crossed users")
	}
	if ok, err := auth.IsMember(ctx, common.ChatID{Value: -2}, user); err != nil || ok {
		t.Fatal("crossed groups")
	}
	if ok, err := NewAuthorizationService(fakeRepo{}, gateway).IsMember(ctx, id, user); err != nil || ok {
		t.Fatal("crossed services")
	}
	if ok, err := auth.IsMember(t.Context(), id, user); err != nil || ok {
		t.Fatal("crossed requests")
	}
	if err := auth.RequirePermission(ctx, id, user, PermissionManageGroupSettings); !errors.Is(err, ErrAccessDenied) {
		t.Fatal("stale permission")
	}
	if err := auth.RequireTelegramAdmin(ctx, id, user); !errors.Is(err, ErrAccessDenied) {
		t.Fatal("stale administrator")
	}
	if err := auth.RequireManager(ctx, id, user); !errors.Is(err, ErrAccessDenied) {
		t.Fatal("stale manager")
	}
	if ok, err := auth.IsMember(ctx, id, user); err != nil || ok {
		t.Fatal("newer result lost")
	}
	ctx = auth.WithMenuMembership(t.Context(), user)
	gateway.err = errors.New("temporary")
	if _, err := auth.CanManage(ctx, id, user); !errors.Is(err, gateway.err) {
		t.Fatal("missed role error")
	}
	gateway.role, gateway.err = RoleMember, nil
	if ok, err := auth.IsMember(ctx, id, user); err != nil || !ok {
		t.Fatal("failure cached as denial")
	}
}
