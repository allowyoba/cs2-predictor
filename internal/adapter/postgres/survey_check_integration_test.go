//go:build integration

package postgres_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/platform/common"
)

func TestSurveyCheckScheduledOnceAfterNativeDeadline(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	end := time.Now().Add(24 * time.Hour).Unix()
	raw := fmt.Sprintf(`{"chatId":-883,"messageId":18,"topic":9,"question":"Choose","options":["A","B"],"multiple":false,"closeDate":%d}`, end)
	for range 2 {
		if err := o.TrackSettingsSurvey(ctx, "timed", id, []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	if err := o.TrackSettingsSurvey(ctx, "legacy", id, []byte(`{"options":["A","B"]}`)); err != nil {
		t.Fatal(err)
	}
	var n int
	var valid bool
	err := pool.QueryRow(ctx, `SELECT count(*),coalesce(bool_and(aggregate_id='timed' AND next_attempt_at=to_timestamp($1)+interval '2 minutes' AND payload='{"chatId":-883,"messageId":18,"topic":9}'::jsonb),false) FROM outbox_event WHERE event_type='telegram.settings-survey-check'`, end).Scan(&n, &valid)
	if err != nil || n != 1 || !valid {
		t.Fatalf("expected one deferred survey check, got %d: %v", n, err)
	}
	if msgs, err := o.Pending(ctx, 5); err != nil || len(msgs) != 0 {
		t.Fatal("check was ready before deadline", err)
	}
	topic := int64(9)
	if report, err := o.BeginSurveyCheck(ctx, "timed", id, 18, &topic); err != nil || report.CloseDate != 0 {
		t.Fatal("early check was allowed", err)
	}
}

func TestSurveyCheckDestinationAndExpiry(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	ago := time.Now().Add(-3 * time.Minute).Unix()
	for poll, end := range map[string]int64{"due": ago, "expired": ago - 86400, "notdue": time.Now().Add(-time.Minute).Unix()} {
		raw := fmt.Sprintf(`{"chatId":-883,"messageId":18,"topic":null,"question":"Choose","options":["A","B"],"multiple":false,"closeDate":%d}`, end)
		if err := o.TrackSettingsSurvey(ctx, poll, id, []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	total := 3
	result := common.SurveyClosure{PollID: "due", ChatID: id, MessageID: 18, FromCheck: true, TotalVoters: &total, Options: []string{"A", "B"}, Counts: []int{1, 2}}
	if added, err := o.CompleteSettingsSurvey(ctx, result); err != nil || added {
		t.Fatal("unrequested check recorded", err)
	}
	deny := func(poll string, chatID common.ChatID, messageID int64, topic *int64) {
		t.Helper()
		if r, err := o.BeginSurveyCheck(ctx, poll, chatID, messageID, topic); err != nil || r.CloseDate != 0 {
			t.Fatal("unexpected edit allowed", err)
		}
	}
	topic := int64(8)
	deny("due", id, 18, &topic)
	deny("due", common.ChatID{Value: -882}, 18, nil)
	deny("due", id, 19, nil)
	deny("expired", id, 18, nil)
	deny("notdue", id, 18, nil)
	setActive := func(active bool) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE telegram_chat SET active=$2 WHERE id=$1`, id.Value, active); err != nil {
			t.Fatal(err)
		}
	}
	setActive(false)
	deny("due", id, 18, nil)
	setActive(true)
	if r, err := o.BeginSurveyCheck(ctx, "due", id, 18, nil); err != nil || r.CloseDate != ago || r.Question != "Choose" {
		t.Fatal("expected current destination", err)
	}
	for _, bad := range []func(*common.SurveyClosure){
		func(r *common.SurveyClosure) { r.Multiple = true },
		func(r *common.SurveyClosure) { r.Options = []string{"B", "A"} },
		func(r *common.SurveyClosure) { r.TotalVoters = nil },
		func(r *common.SurveyClosure) { zero := 0; r.TotalVoters = &zero; r.Counts = []int{0, 0} },
		func(r *common.SurveyClosure) { r.MessageID++ },
		func(r *common.SurveyClosure) { r.ChatID.Value++ },
	} {
		copyResult := result
		bad(&copyResult)
		if added, err := o.CompleteSettingsSurvey(ctx, copyResult); err != nil || added {
			t.Fatal("unverified counts accepted", err)
		}
	}
	// A webhook racing the edit wins without a second job or an overwritten tally.
	newer := common.SurveyClosure{PollID: "due", Options: result.Options, Counts: []int{2, 1}, TotalVoters: &total}
	if added, err := o.CompleteSettingsSurvey(ctx, newer); err != nil || !added {
		t.Fatal("webhook refused", err)
	}
	if added, err := o.CompleteSettingsSurvey(ctx, result); err != nil || added {
		t.Fatal("check overwrote webhook", err)
	}
	deny("due", id, 18, nil)
	var ok bool
	if err := pool.QueryRow(ctx, `SELECT payload @> '{"countsSource":"telegram_update","counts":[2,1]}'::jsonb
	 AND (SELECT count(*) FROM outbox_event WHERE event_type='telegram.settings-survey-result')=1
	 FROM settings_survey_poll WHERE poll_id='due'`).Scan(&ok); err != nil || !ok {
		t.Fatal("webhook or summary changed", err)
	}
}

func TestSurveyCheckWithoutWebhookToOriginalTopic(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o, chats := pg.NewOutbox(pool), pg.NewChatRepository(pool)
	id := common.ChatID{Value: -883}
	const key = "overdue"
	end := time.Now().Add(-10 * time.Minute).Unix()
	raw := fmt.Sprintf(`{"chatId":-883,"messageId":18,"topic":9,"question":"Choose","options":["A","B"],"multiple":true,"closeDate":%d}`, end)
	if err := o.TrackSettingsSurvey(ctx, key, id, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	events, err := o.Pending(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Type != "telegram.settings-survey-check" {
		t.Fatal("missing scheduled check", err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Chat     int64                   `json:"chat_id"`
			Message  int64                   `json:"message_id"`
			Topic    int64                   `json:"message_thread_id"`
			Text     string                  `json:"text"`
			Keyboard telegram.InlineKeyboard `json:"reply_markup"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Chat != id.Value {
			t.Error("wrong group")
		}
		switch calls.Add(1) {
		case 1:
			rows := req.Keyboard.InlineKeyboard
			if r.URL.Path != "/bot-test/editMessageReplyMarkup" || req.Message != 18 || len(rows) != 1 || len(rows[0]) != 1 || rows[0][0].CopyText == nil || rows[0][0].CopyText.Text != "/survey_result" {
				t.Error("did not update the original poll")
			}
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":18,"chat":{"id":-883,"type":"supergroup"},"message_thread_id":9,"edit_date":%d,
			  "poll":{"id":"overdue","type":"regular","question":"Choose","is_anonymous":true,"is_closed":true,"allows_multiple_answers":true,
			  "total_voter_count":3,"options":[{"text":"A","voter_count":2},{"text":"B","voter_count":3}]}}}`, end+140)
		case 2:
			if r.URL.Path != "/bot-test/sendMessage" || req.Topic != 9 || !strings.Contains(req.Text, "A · 2") || !strings.Contains(req.Text, "B · 3") {
				t.Error("incorrect summary")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":19,"message_thread_id":9,"chat":{"id":-883,"type":"supergroup"}}}`)
		case 3:
			if r.URL.Path != "/bot-test/editMessageReplyMarkup" || req.Message != 18 || len(req.Keyboard.InlineKeyboard) != 0 {
				t.Error("unexpected keyboard after delivery")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"message to edit not found"}`)
		default:
			t.Error("duplicate Telegram call")
		}
	}))
	defer server.Close()
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	c := telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "-test"}, server.Client())
	check := &telegram.SurveyCheckPublisher{Store: o, Client: c, Chats: chats, Texts: texts}
	summary := &telegram.SettingsSurveyPublisher{Store: o, Client: c, Chats: chats, Texts: texts}
	dispatch := &app.OutboxDispatcher{Outbox: o, Lock: pg.NewClusterLock(pool), BatchSize: 10, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Metrics: app.NewMetrics(prometheus.NewRegistry()),
		Publishers: []common.OutboxPublisher{check, telegram.WithQuietHours(summary, chats, common.FixedClock(time.Now()))}}
	dispatch.Dispatch(ctx)
	pending, err := o.Pending(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].Type != "telegram.settings-survey-result" {
		t.Fatal("one summary expected", err)
	}
	dispatch.Dispatch(ctx)
	if err := check.Publish(ctx, events[0]); err != nil {
		t.Fatal(err)
	}
	if err := summary.Publish(ctx, pending[0]); err != nil {
		t.Fatal(err)
	}
	total := 3
	if added, err := o.CompleteSettingsSurvey(ctx, common.SurveyClosure{PollID: key, Options: []string{"A", "B"}, Counts: []int{3, 2}, Multiple: true, TotalVoters: &total}); err != nil || added {
		t.Fatal("late webhook was not idempotent", err)
	}
	reports, err := o.SurveyReports(ctx, id, 1, 0)
	if err != nil || len(reports) != 1 || !reports[0].Completed || !reports[0].Delivered || reports[0].Archived || reports[0].ResultMessageID != 19 || calls.Load() != 3 {
		t.Fatal("receipt lost or duplicate send", err)
	}
	var clean bool
	if err := pool.QueryRow(ctx, `SELECT payload @> '{"countsSource":"telegram_edit","counts":[2,3],"totalVoters":3}'::jsonb
	AND NOT EXISTS(SELECT 1 FROM prediction_vote) AND NOT EXISTS(SELECT 1 FROM telegram_user)
	AND (SELECT count(*) FROM outbox_event WHERE published_at IS NOT NULL)=2 FROM settings_survey_poll WHERE poll_id='overdue'`).Scan(&clean); err != nil || !clean {
		t.Fatal("unexpected persisted state", err)
	}
}

func TestSurveyCheckIssueIsScopedAndLateClosureWins(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	store := pg.NewOutbox(pool)
	id, topic := common.ChatID{Value: -883}, int64(9)
	end := time.Now().Add(-10 * time.Minute).Unix()
	raw := fmt.Sprintf(`{"chatId":-883,"messageId":18,"topic":9,"question":"Choose","options":["A","B"],"multiple":false,"closeDate":%d}`, end)
	if err := store.TrackSettingsSurvey(ctx, "check-reason", id, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	begin := func() common.SurveyCheck {
		t.Helper()
		c, err := store.BeginSurveyCheck(ctx, "check-reason", id, 18, &topic)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	report := func() common.SurveyReport {
		t.Helper()
		r, err := store.SurveyReports(ctx, id, 1, 0)
		if err != nil || len(r) != 1 {
			t.Fatal("missing survey", err)
		}
		return r[0]
	}
	record := func(c common.SurveyCheck, issue common.SurveyCheckIssue) {
		t.Helper()
		if err := store.RecordSurveyCheckIssue(ctx, c, issue); err != nil {
			t.Fatal(err)
		}
	}
	stale := begin()
	check := begin()
	if check.StartedAt.IsZero() || !stale.StartedAt.Before(check.StartedAt) {
		t.Fatal("missing attempt timestamp")
	}
	if store.RecordSurveyCheckIssue(ctx, check, "private-detail") == nil {
		t.Fatal("invalid diagnostic accepted")
	}
	record(stale, common.SurveyCheckMismatch)
	for _, alter := range []func(*common.SurveyCheck){
		func(c *common.SurveyCheck) { c.ChatID.Value++ },
		func(c *common.SurveyCheck) { c.PollID += "x" },
		func(c *common.SurveyCheck) { c.MessageID++ },
		func(c *common.SurveyCheck) { c.Topic = nil },
	} {
		changed := check
		alter(&changed)
		record(changed, common.SurveyCheckMismatch)
	}
	if report().RecheckIssue != "" {
		t.Fatal("wrong attempt changed the status")
	}
	record(check, common.SurveyCheckNoTally)
	record(check, common.SurveyCheckTotals)
	if !begin().StartedAt.IsZero() {
		t.Fatal("terminal issue allowed another edit")
	}
	if r := report(); r.RecheckIssue != common.SurveyCheckNoTally || r.Completed || r.TotalVoters != nil || len(r.Counts) > 0 {
		t.Fatal("wrong unconfirmed state")
	}
	var clean bool
	if err := pool.QueryRow(ctx, `SELECT NOT payload ?| ARRAY['counts','totalVoters','countsSource','closureIssue','resultSentAt']
      AND NOT EXISTS(SELECT 1 FROM outbox_event WHERE event_type='telegram.settings-survey-result')
      FROM settings_survey_poll WHERE poll_id='check-reason'`).Scan(&clean); err != nil || !clean {
		t.Fatal("unconfirmed votes stored or summary queued", err)
	}
	zero := 0
	answer := common.SurveyClosure{PollID: "check-reason", Options: []string{"A", "B"}, Counts: []int{0, 0}, TotalVoters: &zero}
	if saved, err := store.CompleteSettingsSurvey(ctx, answer); err != nil || !saved {
		t.Fatal("late webhook ignored", err)
	}
	record(check, common.SurveyCheckMismatch)
	if r := report(); r.RecheckIssue != "" || !r.Completed || r.TotalVoters == nil || *r.TotalVoters != 0 {
		t.Fatal("verified zero not shown")
	}
	if err := pool.QueryRow(ctx, `SELECT payload @> '{"countsSource":"telegram_update","recheckIssue":"no_tally"}'::jsonb
      AND (SELECT count(*) FROM outbox_event WHERE event_type='telegram.settings-survey-result')=1
      FROM settings_survey_poll WHERE poll_id='check-reason'`).Scan(&clean); err != nil || !clean {
		t.Fatal("history changed after closure", err)
	}
}
