package telegram

import (
	"context"
	"errors"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type reminderTargets struct {
	next  []prediction.ReminderTarget
	reads int
}

func (r *reminderTargets) PollReminderTarget(context.Context, common.PollID, common.UserID, time.Time, time.Time, time.Time) (prediction.ReminderTarget, error) {
	r.reads++
	return r.next[r.reads-1], nil
}

func TestReminderRechecksAccessAndVote(t *testing.T) {
	now := time.Now().UTC()
	initial := prediction.ReminderTarget{ChatID: common.ChatID{Value: -1}, ClosesAt: now.Add(time.Minute), Link: "initial"}
	refreshed := initial
	refreshed.Link = "current"
	refreshed.ClosesAt = now.Add(2 * time.Minute)
	moved := initial
	moved.ChatID.Value = -2
	for _, tc := range []struct {
		name          string
		role          chat.MemberRole
		membershipErr error
		targets       []prediction.ReminderTarget
		discard       bool
	}{
		{name: "left", role: chat.RoleLeft, targets: []prediction.ReminderTarget{initial}, discard: true},
		{name: "kicked", role: chat.RoleKicked, targets: []prediction.ReminderTarget{initial}, discard: true},
		{name: "membership unavailable", membershipErr: errors.New("temporary"), targets: []prediction.ReminderTarget{initial}},
		{name: "vote before check", role: chat.RoleMember, targets: []prediction.ReminderTarget{{}}, discard: true},
		{name: "vote during check", role: chat.RoleMember, targets: []prediction.ReminderTarget{initial, {}}, discard: true},
		{name: "different group", role: chat.RoleMember, targets: []prediction.ReminderTarget{initial, moved}, discard: true},
		{name: "updated link and time", role: chat.RoleMember, targets: []prediction.ReminderTarget{initial, refreshed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &reminderTargets{next: tc.targets}
			p := pollReminderPublisher{store: store, clock: common.FixedClock(now), lead: 30 * time.Minute, authorization: chat.NewAuthorizationService(nil, fakeMembership{role: tc.role, err: tc.membershipErr})}
			target, err := p.verifiedTarget(context.Background(), common.NewPollID(), common.UserID{Value: 7}, now)
			var discarded *common.DiscardedError
			if store.reads != len(tc.targets) || errors.As(err, &discarded) != tc.discard {
				t.Fatal("unexpected access check")
			}
			if tc.membershipErr != nil && !errors.Is(err, tc.membershipErr) {
				t.Fatal("temporary error should retry")
			}
			if err != nil && target != (prediction.ReminderTarget{}) {
				t.Fatal("restricted data returned on failure")
			}
			if err == nil && target != refreshed {
				t.Fatal("stale reminder")
			}
		})
	}
}
