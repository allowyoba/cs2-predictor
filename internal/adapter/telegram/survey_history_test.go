package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type historySurveys struct {
	common.Outbox
	id      common.ChatID
	reports []common.SurveyReport
	reads   int
}

func (r *historySurveys) SurveyReports(_ context.Context, id common.ChatID, limit, offset int) ([]common.SurveyReport, error) {
	r.reads++
	if r.id != id || limit != surveysPerPage+1 {
		return nil, errors.New("bad history scope")
	}
	if offset >= len(r.reports) {
		return nil, nil
	}
	return r.reports[offset:min(len(r.reports), offset+limit)], nil
}

func TestSurveyHistoryOnlyForCurrentAdminInPrivate(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	h, chats := newTestHandler(t, srv)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -1000000000883})
	now := time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	topic, total := int64(42), 4
	data := &historySurveys{id: s.ChatID, reports: []common.SurveyReport{
		{Question: "Open", Options: []string{"hidden"}, Counts: []int{73}, MessageID: 5, CloseDate: now.Add(time.Hour).Unix()},
		{Question: "Overdue", CloseDate: now.Add(-6 * time.Minute).Unix()},
		{Question: "Closed <&>", Options: []string{"A&B", "C"}, Counts: []int{3, 2}, TotalVoters: &total, MessageID: 6, ResultMessageID: 7, Topic: &topic, Delivered: true, Completed: true},
		{Question: "Earlier", Archived: true, Completed: true, Options: []string{"Old"}, Counts: []int{2}},
	}}
	h.Outbox = data
	actor := common.UserID{Value: 42}
	cb := &CallbackQuery{ID: "test", From: User{ID: actor.Value}, Message: &Message{MessageID: 5, Chat: Chat{ID: s.ChatID.Value, Type: "supergroup"}}}
	run := func() error { _, err := h.routeCallback(t.Context(), cb, s, surveyPageData(17, 0)); return err }
	if !errors.Is(run(), chat.ErrAccessDenied) {
		t.Fatal("history visible in group")
	}
	cb.Message.Chat = Chat{ID: 123, Type: "private"}
	if !errors.Is(run(), chat.ErrAccessDenied) {
		t.Fatal("history visible to another recipient")
	}
	cb.Message.Chat.ID = actor.Value
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	if !errors.Is(run(), chat.ErrAccessDenied) || data.reads != 0 || len(*calls) != 0 {
		t.Fatal("former admin saw history")
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleOwner})
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatal("unexpected message count")
	}
	body := stringValue((*calls)[0]["text"])
	for _, v := range []string{"Open", "/survey_result", "Closed &lt;&amp;&gt;", "A&amp;B · 3", "Проголосовали — 4", "Сводка отправлена"} {
		if !strings.Contains(body, v) {
			t.Fatal("missing", v)
		}
	}
	if strings.Contains(body, "hidden") || strings.Contains(body, "Earlier") {
		t.Fatal("live or off-page counts leaked")
	}
	keys, links := findKeyboardButtons(*calls)
	for _, item := range []string{"ask:history:17:1", "ask:pick:17"} {
		if !strings.Contains(strings.Join(keys, " "), item) {
			t.Fatal("missing navigation", item)
		}
	}
	for _, suffix := range []string{"/883/5", "/883/42/6", "/883/42/7"} {
		if !strings.Contains(strings.Join(links, " "), suffix) {
			t.Fatal("lost original scope")
		}
	}

	action := common.MenuAction{ChatID: &s.ChatID.Value, Callback: chatScope(s.ChatID).prefix() + surveyPageData(17, 1)}
	view, err := h.Menu(t.Context(), actor, s.Locale, action)
	raw, _ := json.Marshal(view)
	if err != nil || len(*calls) != 1 || !strings.Contains(string(raw), "Earlier") || strings.Contains(string(raw), "Closed") {
		t.Fatal("wrong Mini App page", err)
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	if _, err := h.Menu(t.Context(), actor, s.Locale, action); !errors.Is(err, chat.ErrAccessDenied) || data.reads != 2 {
		t.Fatal("revocation not respected")
	}
}

func TestSurveyHistoryWaitsForFinalCounts(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	h, _ := newTestHandler(t, srv)
	s := chat.Settings{Locale: common.LocaleEN}
	now := time.Now().UTC().Truncate(time.Second)
	h.Clock = common.FixedClock(now)
	for _, tc := range []struct {
		report common.SurveyReport
		want   string
	}{
		{common.SurveyReport{}, "unknown"},
		{common.SurveyReport{ClosureIssue: "mode"}, "number of choices"},
		{common.SurveyReport{OpenUpdateSeen: true, CloseDate: now.Add(-6 * time.Minute).Unix()}, "update during voting"},
		{common.SurveyReport{OpenUpdateSeen: true, CloseDate: now.Add(time.Hour).Unix()}, "Voting closes"},
		{common.SurveyReport{ClosureIssue: "totals"}, "incomplete or inconsistent totals"},
		{common.SurveyReport{ClosureIssue: "options"}, "options or their order"},
		{common.SurveyReport{CloseDate: now.Unix()}, "Waiting for results"},
		{common.SurveyReport{CloseDate: now.Add(-5 * time.Minute).Unix()}, "/survey_result"},
		{common.SurveyReport{Completed: true}, "unconfirmed"},
		{common.SurveyReport{Completed: true, Options: []string{"A", "B"}, Counts: []int{1}}, "unavailable"},
		{common.SurveyReport{Completed: true, Archived: true}, "Archived"},
	} {
		if !strings.Contains(h.surveyReport(tc.report, s, 1), tc.want) {
			t.Fatal("wrong status", tc.want)
		}
	}
}

func TestSurveyRecheckHistoryRequiresConfirmation(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	h, _ := newTestHandler(t, srv)
	now := time.Now().UTC().Truncate(time.Second)
	h.Clock = common.FixedClock(now)
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		s := chat.Settings{Locale: locale}
		for _, issue := range []common.SurveyCheckIssue{
			common.SurveyCheckNoTally, common.SurveyCheckMismatch, common.SurveyCheckTotals,
			common.SurveyCheckNotClosed, common.SurveyCheckUnavailable,
		} {
			item := common.SurveyReport{OpenUpdateSeen: true, RecheckIssue: issue, CloseDate: now.Add(-3 * time.Minute).Unix()}
			if !strings.Contains(h.surveyReport(item, s, 1), text(t, locale, "setup.waiting")) {
				t.Fatal("recovery advised too early")
			}
			item.CloseDate = now.Add(-5 * time.Minute).Unix()
			want := text(t, locale, "setup.recheck_"+string(issue))
			if !strings.Contains(h.surveyReport(item, s, 1), want) || !strings.Contains(want, "/survey_result") {
				t.Errorf("missing reason or action for %s, %s", locale, issue)
			}
			item.ClosureIssue = "mode"
			if !strings.Contains(h.surveyReport(item, s, 1), text(t, locale, "setup.reject_mode")) {
				t.Fatal("webhook diagnostic lost")
			}
			item.Completed, item.Delivered = true, true
			if strings.Contains(h.surveyReport(item, s, 1), "/survey_result") {
				t.Fatal("completed poll still suggests manual recovery")
			}
		}
		item := common.SurveyReport{RecheckIssue: "private-detail", CloseDate: now.Add(-time.Hour).Unix()}
		if strings.Contains(h.surveyReport(item, s, 1), "private-detail") {
			t.Fatal("unexpected status displayed")
		}
	}
}
