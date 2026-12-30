package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"cybersport-predictor/internal/platform/common"
)

const checkedMessage = `{"message_id":18,"message_thread_id":9,"chat":{"type":"supergroup","id":-883},"edit_date":150,
 "poll":{"type":"regular","id":"abc","question":"Choose","is_closed":true,"is_anonymous":true,"allows_multiple_answers":false,
 "total_voter_count":3,"options":[{"text":"A","voter_count":1},{"text":"B","voter_count":2}]}}`

func TestSurveyCheckVerifiesReturnedMessage(t *testing.T) {
	topic := int64(9)
	target := surveyResult{ChatID: -883, MessageID: 18, Topic: &topic}
	report := common.SurveyCheck{PollID: "abc", CloseDate: 100, Question: "Choose"}
	read := func(data string) bool {
		t.Helper()
		result, issue := target.checkedSurvey(json.RawMessage(data), report)
		ok := issue == ""
		if ok && (!result.FromCheck || result.ChatID.Value != target.ChatID || result.MessageID != 18 || result.Multiple || len(result.Counts) != 2 || result.Counts[1] != 2) {
			t.Fatal("unbound check")
		}
		return ok
	}
	if !read(checkedMessage) {
		t.Fatal("verified poll rejected")
	}
	for i, pair := range [][2]string{
		{`"message_id":18`, `"message_id":20`},
		{`"message_thread_id":9`, `"message_thread_id":10`},
		{`"message_thread_id":9,`, ""},
		{`"id":-883`, `"id":-882`},
		{"supergroup", "private"},
		{`"edit_date":150`, `"edit_date":99`},
		{`"edit_date":150,`, ""},
		{"abc", "other"},
		{"regular", "quiz"},
		{"Choose", "Different"},
		{`"is_closed":true`, `"is_closed":false`},
		{`"is_anonymous":true`, `"is_anonymous":false`},
		{`"is_anonymous":true,`, ""},
		{`"allows_multiple_answers":false,`, ""},
		{`"total_voter_count":3`, `"total_voter_count":2`},
		{`"voter_count":2`, `"voter_count":null`},
	} {
		if read(strings.Replace(checkedMessage, pair[0], pair[1], 1)) {
			t.Errorf("accepted mismatched field %d", i)
		}
	}
	empty := strings.NewReplacer(`"voter_count":1`, `"voter_count":0`, `"voter_count":2`, `"voter_count":0`, `"total_voter_count":3`, `"total_voter_count":0`).Replace(checkedMessage)
	if read(empty) || read("true") || read("{}") {
		t.Fatal("unconfirmed result accepted")
	}
	target.Topic = nil
	if read(checkedMessage) || !read(strings.Replace(checkedMessage, `"message_thread_id":9,`, "", 1)) {
		t.Fatal("unthreaded destination mismatch")
	}
}

type checkCapture struct {
	surveyCapture
	report common.SurveyCheck
	issues []common.SurveyCheckIssue
}

func (c *checkCapture) BeginSurveyCheck(context.Context, string, common.ChatID, int64, *int64) (common.SurveyCheck, error) {
	return c.report, nil
}

func (c *checkCapture) RecordSurveyCheckIssue(_ context.Context, _ common.SurveyCheck, issue common.SurveyCheckIssue) error {
	c.issues = append(c.issues, issue)
	return nil
}

func TestSurveyCheckReplayAndRateLimit(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/editMessageReplyMarkup") {
			t.Error("unexpected method")
		}
		switch calls.Add(1) {
		case 1:
			_, _ = io.WriteString(w, `{"ok":false,"error_code":429,"parameters":{"retry_after":2},"description":"rate limited"}`)
		case 2:
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"message is not modified"}`)
		case 3:
			var req struct {
				Markup InlineKeyboard `json:"reply_markup"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Markup.InlineKeyboard) != 0 {
				t.Error("expected edit after lost response")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":`+checkedMessage+`}`)
		case 4:
			_, _ = io.WriteString(w, `{"ok":false,"error_code":403,"description":"private test detail"}`)
		case 5:
			_, _ = io.WriteString(w, `{"ok":false,"error_code":500,"description":"private test detail"}`)
		default:
			t.Error("unexpected retry")
		}
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	store := &checkCapture{}
	p := SurveyCheckPublisher{Client: h.Client, Chats: chats, Store: store, Texts: h.Texts}
	e := common.OutboxMessage{AggregateID: "abc", Payload: `{"chatId":-883,"messageId":18,"topic":9}`}
	ctx := common.WithQueuedDelivery(t.Context())
	if p.Publish(ctx, e) != nil || calls.Load() != 0 {
		t.Fatal("completed poll was edited")
	}
	store.report = common.SurveyCheck{PollID: "abc", CloseDate: 100, Question: "Choose"}
	var wait *common.DeferredError
	if !errors.As(p.Publish(ctx, e), &wait) || !wait.HoldRecipient || len(store.results) != 0 {
		t.Fatal("rate limit not deferred")
	}
	if err := p.Publish(ctx, e); err != nil || len(store.results) != 1 || !store.results[0].FromCheck {
		t.Fatal("failed to retry lost edit", err)
	}
	var discard *common.DiscardedError
	if !errors.As(p.Publish(ctx, e), &discard) || discard.Reason != "unavailable" {
		t.Fatal("permanent failure not discarded")
	}
	if err := p.Publish(ctx, e); err == nil || err.Error() != "telegram_500" {
		t.Fatal("unexpected failure category")
	}
	if len(store.issues) != 1 || store.issues[0] != common.SurveyCheckUnavailable {
		t.Fatal("only a permanent failure should be recorded")
	}
	if calls.Load() != 5 || len(store.results) != 1 {
		t.Fatal("failure changed stored result")
	}
}

func TestSurveyCheckLinksConfirmedSummary(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			if !strings.HasSuffix(r.URL.Path, "/sendMessage") {
				t.Error("expected summary")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":57,"message_thread_id":9,"chat":{"id":-1000000000883,"type":"supergroup"}}}`)
		case 2:
			var req struct {
				ID     int64          `json:"message_id"`
				Markup InlineKeyboard `json:"reply_markup"`
			}
			if !strings.HasSuffix(r.URL.Path, "/editMessageReplyMarkup") || json.NewDecoder(r.Body).Decode(&req) != nil || req.ID != 18 {
				t.Error("incorrect link target")
			}
			rows := req.Markup.InlineKeyboard
			if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0].URL == nil || *rows[0][0].URL != "https://t.me/c/883/9/57" {
				t.Error("wrong topic or summary link")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
		default:
			t.Error("duplicate summary")
		}
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	targetTestChat(t, h, chats, common.ChatID{Value: -1000000000883})
	store := &surveyCapture{}
	p := SettingsSurveyPublisher{Client: h.Client, Store: store, Chats: chats, Texts: h.Texts}
	e := common.OutboxMessage{AggregateID: "abc", Payload: `{"chatId":-1000000000883,"messageId":18,"topic":9,"question":"Choose","options":["A","B"],"counts":[1,2],"totalVoters":3,"recheckAt":"2026-01-02T03:04:05Z"}`}
	for range 2 {
		if err := p.Publish(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if !store.sent || store.summaryID != 57 || calls.Load() != 2 {
		t.Fatal("incorrect receipt")
	}
}

func TestSurveyCheckRejectionCategories(t *testing.T) {
	topic := int64(9)
	target := surveyResult{ChatID: -883, MessageID: 18, Topic: &topic}
	check := common.SurveyCheck{PollID: "abc", CloseDate: 100, Question: "Choose"}
	for _, tc := range []struct {
		before, after string
		want          common.SurveyCheckIssue
	}{
		{`"message_thread_id":9`, `"message_thread_id":10`, common.SurveyCheckMismatch},
		{`"question":"Choose"`, `"question":"Other"`, common.SurveyCheckMismatch},
		{`"is_closed":true`, `"is_closed":false`, common.SurveyCheckNotClosed},
		{`"edit_date":150`, `"edit_date":99`, common.SurveyCheckNotClosed},
		{`"total_voter_count":3`, `"total_voter_count":0`, common.SurveyCheckNoTally},
		{`"total_voter_count":3,`, "", common.SurveyCheckNoTally},
		{`"total_voter_count":3`, `"total_voter_count":-1`, common.SurveyCheckTotals},
		{`"voter_count":1`, `"voter_count":null`, common.SurveyCheckTotals},
		{`"voter_count":2`, `"voter_count":1`, common.SurveyCheckTotals},
	} {
		raw := strings.Replace(checkedMessage, tc.before, tc.after, 1)
		result, issue := target.checkedSurvey(json.RawMessage(raw), check)
		if issue != tc.want || !issue.Valid() || result.TotalVoters != nil || len(result.Counts) != 0 {
			t.Errorf("wrong rejection for %s or leaked counts", tc.want)
		}
	}
}
