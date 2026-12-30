//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type surveyManagerRole struct{}

func (surveyManagerRole) Role(context.Context, common.ChatID, common.UserID) (chat.MemberRole, error) {
	return chat.RoleAdministrator, nil
}

func TestSurveyDeliveryAfterRestart(t *testing.T) {
	for _, setup := range []bool{false, true} {
		for _, scenario := range []string{"lost", "gateway", "limited", "rejected", "sent", "receipt", "empty", "interrupted", "ack"} {
			t.Run(fmt.Sprintf("setup=%t/%s", setup, scenario), func(t *testing.T) {
				pool, ctx, _ := normalizationFixture(t)
				o, chats := pg.NewOutbox(pool), pg.NewChatRepository(pool)
				id := common.ChatID{Value: -883}
				config, err := chats.Find(ctx, id)
				if err != nil || config == nil {
					t.Fatal("missing chat")
				}
				var target string
				if setup {
					target = "/bot-test/sendPoll"
					data, err := json.Marshal(map[string]any{"chatId": id.Value, "topic": config.DefaultTopicID, "locale": config.Locale, "requestedBy": 77, "question": "Choose", "options": []string{"A", "B"}, "multiple": false, "setupKey": "1"})
					if err != nil {
						t.Fatal(err)
					}
					if ok, err := o.QueueSetupSurvey(ctx, id, "1", string(data)); err != nil || !ok {
						t.Fatal("setup")
					}
				} else {
					target = "/bot-test/sendMessage"
					if err := o.TrackSettingsSurvey(ctx, "missing", id, []byte(`{"chatId":-883,"messageId":18,"topic":9,"question":"Choose","options":["A","B"],"multiple":false}`)); err != nil {
						t.Fatal(err)
					}
					total := 3
					if ok, err := o.CompleteSettingsSurvey(ctx, common.SurveyClosure{PollID: "missing", Options: []string{"A", "B"}, Counts: []int{1, 2}, TotalVoters: &total}); err != nil || !ok {
						t.Fatal("closure")
					}
				}
				const makeDue = "UPDATE outbox_event SET next_attempt_at=now() WHERE published_at IS NULL AND event_type IN ('telegram.settings-survey-result','telegram.setup-survey')"
				if scenario == "receipt" {
					if _, err = pool.Exec(ctx, `CREATE OR REPLACE FUNCTION test_survey_refuse_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic write failure'; END; $$;
  CREATE TRIGGER reject_receipt BEFORE INSERT OR UPDATE ON settings_survey_poll FOR EACH ROW EXECUTE FUNCTION test_survey_refuse_receipt()`); err != nil {
						t.Fatal(err)
					}
				}
				if scenario == "interrupted" {
					pending, err := o.Pending(ctx, 10)
					if err != nil || len(pending) != 1 {
						t.Fatal("expected one send", err)
					}
					if token, err := o.ClaimSurveyDelivery(ctx, pending[0]); err != nil || token == "" {
						t.Fatal("claim before interruption", err)
					}
				}
				if scenario == "ack" {
					if _, err := pool.Exec(ctx, `CREATE FUNCTION refuse_ack() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic ack failure'; END; $$;
  CREATE TRIGGER reject_ack BEFORE UPDATE OF published_at ON outbox_event FOR EACH ROW EXECUTE FUNCTION refuse_ack()`); err != nil {
						t.Fatal(err)
					}
				}
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != target {
						t.Error("wrong method")
					}
					if calls.Add(1) == 1 {
						switch scenario {
						case "empty":
							_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
							return
						case "lost":
							_, _ = io.WriteString(w, `{"ok":true,"result":`)
							return
						case "gateway":
							w.WriteHeader(502)
							_, _ = io.WriteString(w, `{"ok":false,"error_code":502,"description":"gateway"}`)
							return
						case "limited":
							w.WriteHeader(429)
							_, _ = io.WriteString(w, `{"ok":false,"error_code":429,"parameters":{"retry_after":2},"description":"rate limited"}`)
							return
						case "rejected":
							w.WriteHeader(400)
							_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"rejected"}`)
							return
						}
					}
					if setup {
						_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":19,"poll":{"id":"tracked"}}}`)
						return
					}
					_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":19,"message_thread_id":9,"chat":{"id":-883,"type":"supergroup"}}}`)
				}))
				defer server.Close()
				texts, err := telegram.LoadTexts()
				if err != nil {
					t.Fatal(err)
				}
				dispatch := func() {
					store := pg.NewOutbox(pool)
					client := telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "-test"}, server.Client())
					sender := &telegram.SettingsSurveyPublisher{Store: store, Client: client, Chats: chats, Texts: texts}
					poll := &telegram.SetupSurveyPublisher{Store: store, Client: client, Chats: chats, Clock: common.FixedClock(time.Now()), Authorization: chat.NewAuthorizationService(chats, surveyManagerRole{})}
					dispatcher := &app.OutboxDispatcher{Outbox: store, Lock: pg.NewClusterLock(pool), BatchSize: 10, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Metrics: app.NewMetrics(prometheus.NewRegistry()), Publishers: []common.OutboxPublisher{telegram.WithQuietHours(sender, chats, common.FixedClock(time.Now())), poll}}
					dispatcher.Dispatch(ctx)
				}
				for i := 0; i < 3; i++ {
					dispatch()
					if i == 0 && scenario == "receipt" {
						if _, err = pool.Exec(ctx, "DROP TRIGGER reject_receipt ON settings_survey_poll;DROP FUNCTION test_survey_refuse_receipt()"); err != nil {
							t.Fatal(err)
						}
					}
					if i == 0 && scenario == "ack" {
						if _, err = pool.Exec(ctx, "DROP TRIGGER reject_ack ON outbox_event;DROP FUNCTION refuse_ack()"); err != nil {
							t.Fatal(err)
						}
					}
					if _, err = pool.Exec(ctx, makeDue); err != nil {
						t.Fatal(err)
					}
					if _, err = pool.Exec(ctx, "DELETE FROM outbox_recipient_hold"); err != nil {
						t.Fatal(err)
					}
					if _, err = replayCurrent(ctx, o); err != nil {
						t.Fatal(err)
					}
				}
				tracked := func() bool {
					t.Helper()
					if setup {
						ok, err := o.SetupSurveySent(ctx, id, "1")
						if err != nil {
							t.Fatal(err)
						}
						return ok
					}
					report, err := o.SurveyReports(ctx, id, 1, 0)
					if err != nil || len(report) != 1 || !report[0].Completed {
						t.Fatal("history")
					}
					return report[0].Delivered
				}
				recovered := scenario == "limited" || scenario == "rejected"
				uncertain := scenario == "lost" || scenario == "gateway" || scenario == "receipt" || scenario == "empty"
				want := int32(1)
				if recovered {
					want = 2
				}
				if scenario == "interrupted" {
					uncertain, want = true, 0
				}

				if calls.Load() != want || tracked() == uncertain {
					t.Fatal("unexpected automatic replay or receipt")
				}
				failed, err := o.DeadLetters(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if !uncertain {
					if len(failed) != 0 {
						t.Fatal("confirmed request held for review")
					}
					var pending int
					if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_event WHERE event_type IN ('telegram.settings-survey-result','telegram.setup-survey') AND (published_at IS NULL OR payload ? 'surveyAttempt')`).Scan(&pending); err != nil || pending != 0 {
						t.Fatal("incomplete acknowledgment after restart", err)
					}
					return
				}
				if len(failed) != 1 || failed[0].Unconfirmed != 1 || failed[0].LastError != "survey_unconfirmed" {
					t.Fatal("missing review signal")
				}
				issues, err := o.SurveyDeliveries(ctx, id, "", 3, 0)
				if err != nil || len(issues) != 1 {
					t.Fatal("unconfirmed request not available for review", err)
				}
				var issue struct {
					Attempt string `json:"surveyAttempt"`
					UserID  *int64 `json:"requestedBy"`
				}
				if json.Unmarshal([]byte(issues[0].Payload), &issue) != nil || issue.Attempt == "" || issue.UserID != nil {
					t.Fatal("unsafe issue")
				}
				retry := func(chatID common.ChatID, want bool) {
					t.Helper()
					ok, err := o.RetrySurveyDelivery(ctx, chatID, issue.Attempt)
					if err != nil || ok != want {
						t.Fatal("unexpected retry result", err)
					}
				}
				retry(id, false)
				if _, err = pool.Exec(ctx, `UPDATE outbox_event SET payload=payload||jsonb_build_object('surveyAttemptAt',now()-interval '6 minutes') WHERE payload ? 'surveyAttempt'`); err != nil {
					t.Fatal(err)
				}
				retry(common.ChatID{Value: -884}, false)
				if scenario == "receipt" {
					pollID := ""
					if setup {
						pollID = "confirmed-by-reply"
					}
					for _, expect := range []bool{true, false} {
						ok, err := o.ConfirmSurveyDelivery(ctx, id, issue.Attempt, 19, pollID, time.Now().Add(24*time.Hour).Unix())
						if err != nil || ok != expect {
							t.Fatal("receipt reconciliation", err)
						}
					}
					if !tracked() {
						t.Fatal("failed to restore receipt")
					}
				} else {
					retry(id, true)
					want++
				}
				retry(id, false)
				dispatch()
				if calls.Load() != want || !tracked() {
					t.Fatal("manual review replayed the wrong delivery")
				}
				if unresolved, err := o.SurveyDeliveries(ctx, id, "", 3, 0); err != nil || len(unresolved) > 0 {
					t.Fatal("issue remained", err)
				}
			})
		}
	}
}

func TestSurveyDeliveryClaimAndRecoveryByReply(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o, chats := pg.NewOutbox(pool), pg.NewChatRepository(pool)
	id := common.ChatID{Value: -883}
	const raw = `{"chatId":-883,"topic":9,"requestedBy":77,"locale":"RU","question":"Choose","options":["A","B"],"multiple":false,"setupKey":"1"}`
	if ok, err := o.QueueSetupSurvey(ctx, id, "1", raw); err != nil || !ok {
		t.Fatal("setup", err)
	}
	hold := func(eventType string) {
		t.Helper()
		events, err := o.Pending(ctx, 10)
		if err != nil || len(events) != 1 || events[0].Type != eventType {
			t.Fatal("pending survey", err)
		}
		event := events[0]
		other := event
		other.Payload = `{}`
		if token, err := o.ClaimSurveyDelivery(ctx, other); err != nil || token != "" {
			t.Fatal("different payload claimed")
		}
		var claimed atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				token, err := o.ClaimSurveyDelivery(ctx, event)
				if err != nil {
					t.Error(err)
				}
				if token != "" {
					claimed.Add(1)
				}
			})
		}
		wg.Wait()
		if claimed.Load() != 1 {
			t.Fatal("expected one sender")
		}
		if err := o.Discard(ctx, event.ID, event.OccurredAt, "stale"); err != nil {
			t.Fatal(err)
		}
		if err := o.Failed(ctx, event.ID, event.OccurredAt, "timeout"); err != nil {
			t.Fatal(err)
		}
		if n, err := replayCurrent(ctx, o); err != nil || n != 0 {
			t.Fatal("bulk replay released unresolved send")
		}
		if entries, err := o.SurveyDeliveries(ctx, id, "", 4, 0); err != nil || len(entries) != 1 {
			t.Fatal("missing review")
		}
	}
	hold("telegram.setup-survey")
	if ok, err := o.QueueSetupSurvey(ctx, id, "1", raw); err != nil || ok {
		t.Fatal("double scheduling")
	}
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unexpected Telegram request")
		w.WriteHeader(400)
	}))
	defer server.Close()
	now := time.Now().UTC()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &telegram.UpdateHandler{
		Outbox: o, Chats: chats, Texts: texts, Clock: common.FixedClock(now), Log: log, BotID: 99,
		Authorization: chat.NewAuthorizationService(chats, surveyManagerRole{}), Dedup: pg.NewUpdateDeduplicator(pool),
		Client: telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "-test"}, server.Client()),
	}
	handler := telegram.NewWebhookHandler(telegram.Config{WebhookSecret: "test"}, h)
	reply := func(seq int, body string) {
		t.Helper()
		content := fmt.Sprintf(`{"update_id":%d,"message":{"message_id":%d,"from":{"id":77},"chat":{"id":-883,"type":"supergroup"},"message_thread_id":9,
   "text":"/survey_result","reply_to_message":{"message_id":%d,"date":%d,"chat":{"id":-883,"type":"supergroup"},"message_thread_id":9,"from":{"id":99},%s}}}`, seq, seq+20, seq+10, now.Unix(), body)
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(content))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "test")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusNoContent {
			t.Fatalf("reply returned %d", w.Code)
		}
	}
	poll := `"poll":{"id":"found","question":"Choose","type":"regular","is_anonymous":true,"is_closed":true,"allows_multiple_answers":false,"total_voter_count":3,"options":[{"text":"A","voter_count":1},{"text":"B","voter_count":2}]}`
	reply(8, poll)
	reply(8, poll)
	hold("telegram.settings-survey-result")
	result, err := json.Marshal(strings.Join([]string{texts.Get("survey.result", common.LocaleRU), "Choose", texts.Get("survey.voters", common.LocaleRU, 3), "• A · 1", "• B · 2", texts.Get("survey.apply_manually", common.LocaleRU)}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	reply(9, `"text":`+string(result))
	reply(9, `"text":`+string(result))
	rows, err := o.SurveyReports(ctx, id, 10, 0)
	if err != nil || len(rows) != 1 || !rows[0].Completed || !rows[0].Delivered || rows[0].ResultMessageID != 19 || rows[0].MessageID != 18 || rows[0].Topic == nil || *rows[0].Topic != 9 {
		t.Fatal("missing recovered poll or receipt", err)
	}
	var clean bool
	err = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM outbox_event WHERE published_at IS NOT NULL)=2
  AND NOT EXISTS(SELECT 1 FROM outbox_event WHERE published_at IS NULL)
  AND NOT EXISTS(SELECT 1 FROM prediction_vote)
  AND NOT EXISTS(SELECT 1 FROM settings_survey_poll WHERE payload ?| ARRAY['requestedBy','surveyAttempt','surveyAttemptAt'])`).Scan(&clean)
	if err != nil || !clean {
		t.Fatal("personal data or duplicate jobs persisted", err)
	}
}

func TestSurveyClaimChecksOriginalDestinationAndTotals(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	const data = `{"chatId":-883,"messageId":18,"topic":9,"question":"Choose","options":["A","B"],"multiple":false}`
	if err := o.TrackSettingsSurvey(ctx, "closed", id, []byte(data)); err != nil {
		t.Fatal(err)
	}
	total := 3
	if ok, err := o.CompleteSettingsSurvey(ctx, common.SurveyClosure{PollID: "closed", Options: []string{"A", "B"}, Counts: []int{1, 2}, TotalVoters: &total}); err != nil || !ok {
		t.Fatal("closure", err)
	}
	for _, change := range []string{`{"chatId":-884}`, `{"topic":10}`, `{"question":"Different"}`, `{"counts":[2,1]}`, `{"totalVoters":4}`, `{"options":["B","A"]}`, `{"messageId":17}`} {
		var original string
		if err := pool.QueryRow(ctx, `SELECT payload::text FROM outbox_event WHERE aggregate_id='closed'`).Scan(&original); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE outbox_event SET payload=payload||$1::jsonb WHERE aggregate_id='closed'`, change); err != nil {
			t.Fatal(err)
		}
		pending, err := o.Pending(ctx, 10)
		if err != nil || len(pending) != 1 {
			t.Fatal("pending", err)
		}
		if token, err := o.ClaimSurveyDelivery(ctx, pending[0]); err != nil || token != "" {
			t.Fatal("claim accepted a changed destination or result", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE outbox_event SET payload=$1::jsonb WHERE aggregate_id='closed'`, original); err != nil {
			t.Fatal(err)
		}
	}
}
