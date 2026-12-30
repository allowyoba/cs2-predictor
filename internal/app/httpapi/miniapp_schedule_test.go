package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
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
	if got, err := memberChat(ctx, user, nil, authz); err != nil || got == nil || got.Value != user.Value {
		t.Fatalf("personal schedule scope = %v, %v", got, err)
	}
	if got, err := memberChat(ctx, user, &private, authz); err != nil || got != nil || authz.calls != 0 {
		t.Fatalf("another user's private scope = %v, %v, calls=%d", got, err, authz.calls)
	}
	if got, err := memberChat(ctx, user, &group, authz); err != nil || got != nil || authz.calls != 1 {
		t.Fatalf("nonmember scope = %v, %v, calls=%d", got, err, authz.calls)
	}
	authz.allowed = true
	if got, err := memberChat(ctx, user, &group, authz); err != nil || got == nil || *got != group || authz.calls != 2 {
		t.Fatalf("member scope = %v, %v, calls=%d", got, err, authz.calls)
	}
}

type rangedScheduleStub struct {
	stubMiniAppStats
	total int
	asked int
}

func (s *rangedScheduleStub) SubscriptionSchedule(_ context.Context, _ common.ChatID, _ competition.GameCode, from time.Time, limit int, _ bool) ([]scoring.ScheduledPrediction, error) {
	s.asked = limit
	items := make([]scoring.ScheduledPrediction, min(s.total, limit))
	for i := range items {
		items[i] = scoring.ScheduledPrediction{MatchID: common.NewMatchID(), StartsAt: from.Add(time.Duration(i+1) * time.Minute)}
	}
	return items, nil
}

func TestSchedulePreviewAndCalendarHaveSeparateLimits(t *testing.T) {
	deps := grantedDeps()
	store := &rangedScheduleStub{total: 120}
	deps.Stats = store
	handler := scheduleHandler(deps, nil)
	initData := signInitData(t, `{"id":42,"first_name":"Tester"}`, time.Now())
	request := func(format string) *httptest.ResponseRecorder {
		t.Helper()
		req := settingsRequest(t, http.MethodGet, "/api/miniapp/v1/me/schedule", initData, nil)
		req.SetPathValue("format", format)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	preview := request("")
	var body struct {
		Entries   []scheduleEntryDTO `json:"entries"`
		Truncated bool               `json:"truncated"`
	}
	if err := json.Unmarshal(preview.Body.Bytes(), &body); err != nil || preview.Code != http.StatusOK ||
		len(body.Entries) != schedulePreviewLimit || !body.Truncated || store.asked != schedulePreviewLimit+1 {
		t.Fatalf("preview status=%d entries=%d truncated=%v limit=%d error=%v", preview.Code, len(body.Entries), body.Truncated, store.asked, err)
	}
	full := request("ics")
	if n := strings.Count(full.Body.String(), "BEGIN:VEVENT"); full.Code != http.StatusOK || n != 120 || store.asked != scheduleExportLimit+1 {
		t.Fatalf("calendar status=%d entries=%d limit=%d", full.Code, n, store.asked)
	}
	store.total = scheduleExportLimit + 1
	oversize := request("ics")
	if oversize.Code != http.StatusUnprocessableEntity || strings.Contains(oversize.Body.String(), "BEGIN:VCALENDAR") {
		t.Fatalf("oversize export status=%d", oversize.Code)
	}
}
