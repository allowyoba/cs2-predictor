package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

func TestPersonalScheduleCalendarEscapingAndFolding(t *testing.T) {
	now := time.Date(2026, 12, 3, 21, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	matchID := common.NewMatchID()
	calendar := scheduleCalendar([]scoring.ScheduledPrediction{{
		MatchID: matchID, Version: 2, Status: competition.MatchPostponed, Event: "Cup\r\nBEGIN:VEVENT", First: "A,B", Second: strings.Repeat("Б;", 40), StartsAt: now.Add(time.Hour),
	}}, now)
	for _, want := range []string{
		"UID:" + matchID.Value.String() + "@cs2predictor",
		"DTSTAMP:20261203T180000Z",
		"DTSTART:20261203T190000Z",
		"SEQUENCE:2",
		"STATUS:TENTATIVE",
		"SUMMARY:A\\,B vs Б\\;",
		"DESCRIPTION:Cup\\nBEGIN:VEVENT",
	} {
		if !strings.Contains(calendar, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, line := range strings.Split(calendar, "\r\n") {
		if len(line) > 75 || !utf8.ValidString(line) {
			t.Fatalf("invalid calendar folding: %q", line)
		}
	}
	if strings.Count(calendar, "\r\nBEGIN:VEVENT\r\n") != 1 {
		t.Fatal("event description injected a calendar record")
	}
}

func TestCalendarLabelsUnconfirmedTeams(t *testing.T) {
	now := time.Now()
	calendar := scheduleCalendar([]scoring.ScheduledPrediction{
		{MatchID: common.NewMatchID(), Event: "Cup", First: "A", StartsAt: now},
		{MatchID: common.NewMatchID(), Event: "Cup", StartsAt: now},
	}, now)
	for _, want := range []string{"SUMMARY:A vs TBD", "SUMMARY:Cup · TBD vs TBD"} {
		if !strings.Contains(calendar, want+"\r\n") {
			t.Errorf("missing %q", want)
		}
	}
}

type testScheduleMembership struct {
	calls   int
	allowed bool
}

func (m *testScheduleMembership) HasPermission(context.Context, common.ChatID, common.UserID, chat.Permission) (bool, error) {
	return false, nil
}

func (m *testScheduleMembership) IsMember(context.Context, common.ChatID, common.UserID) (bool, error) {
	m.calls++
	return m.allowed, nil
}

func TestScheduleChatChecksCurrentGroupMembership(t *testing.T) {
	ctx := context.Background()
	user := common.UserID{Value: 5}
	private := common.ChatID{Value: 6}
	group := common.ChatID{Value: -10}
	authz := &testScheduleMembership{}
	if got, err := scheduleChat(ctx, user, nil, authz); err != nil || got == nil || got.Value != user.Value {
		t.Fatalf("personal schedule scope = %v, %v", got, err)
	}
	if got, err := scheduleChat(ctx, user, &private, authz); err != nil || got != nil || authz.calls != 0 {
		t.Fatalf("another user's private scope = %v, %v, calls=%d", got, err, authz.calls)
	}
	if got, err := scheduleChat(ctx, user, &group, authz); err != nil || got != nil || authz.calls != 1 {
		t.Fatalf("nonmember scope = %v, %v, calls=%d", got, err, authz.calls)
	}
	authz.allowed = true
	if got, err := scheduleChat(ctx, user, &group, authz); err != nil || got == nil || *got != group || authz.calls != 2 {
		t.Fatalf("member scope = %v, %v, calls=%d", got, err, authz.calls)
	}
}
