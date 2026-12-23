package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"cs2predictor/internal/platform/common"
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
