package prediction

import (
	"context"
	"testing"
	"time"

	"cybersport-predictor/internal/platform/common"
)

func TestTelegramVoteUsesPersistentChoiceAndPreservesEarlierValidAnswer(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	repo := newInMemoryRepo()
	svc := NewService(repo, &stubGateway{}, common.FixedClock(now))
	poll, err := svc.Create(ctx, testMatch(now.Add(time.Hour)), common.ChatID{Value: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	user := common.UserID{Value: 1}
	for i, tc := range []struct {
		indexes []int
		ids     []string
		want    int
	}{
		{[]int{2}, []string{"old"}, 2},
		{nil, []string{"old"}, 2},
		{[]int{0}, []string{"b"}, 1},
		{[]int{0}, []string{"unknown"}, 1},
		{[]int{0, 2}, nil, 1},
		{[]int{2}, []string{"a", "c"}, 1},
		{nil, []string{""}, 1},
		{[]int{99}, nil, 1},
		{nil, []string{"c"}, 2},
		{[]int{0}, nil, 0},
		{[]int{}, []string{}, -1},
	} {
		if i == 2 {
			for j, id := range []string{"a", "b", "c", "d"} {
				poll.Options[j].PersistentID = id
			}
			if _, err := repo.SavePoll(ctx, poll); err != nil {
				t.Fatal(err)
			}
		}
		if err := svc.RecordTelegramVote(ctx, *poll.TelegramPollID, TelegramVote{
			UserID: user, UpdateID: int64(i + 1), ReceivedAt: now, OptionIDs: tc.indexes, OptionPersistentIDs: tc.ids,
		}); err != nil {
			t.Fatal(err)
		}
		votes, err := repo.Votes(ctx, poll.ID)
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == -1 && len(votes) != 0 || tc.want >= 0 && (len(votes) != 1 || votes[0].OptionIndex != tc.want) {
			t.Fatalf("step %d: wanted option %d, -1 means withdrawal", i, tc.want)
		}
	}
}
