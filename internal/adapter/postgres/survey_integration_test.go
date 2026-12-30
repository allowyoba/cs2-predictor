//go:build integration

package postgres_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/platform/common"
)

func TestSettingsSurveyClosureQueuesOneResultInOriginalTopic(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	outbox := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	const poll = "survey-123"
	payload := []byte(`{"topic":43,"question":"Which?","options":["One","Two"]}`)
	if err := outbox.TrackSettingsSurvey(ctx, poll, id, payload); err != nil {
		t.Fatal(err)
	}
	for _, counts := range [][]int{nil, {3}} {
		if _, err := outbox.CompleteSettingsSurvey(ctx, common.SurveyClosure{PollID: poll, Options: []string{"One", "Two"}, Counts: counts}); err != nil {
			t.Fatal(err)
		}
	}
	for i, votes := range [][]int{{3, 5}, {0, 0}} {
		voters := []int{6, 0}[i]
		if _, err := outbox.CompleteSettingsSurvey(ctx, common.SurveyClosure{PollID: poll, Options: []string{"One", "Two"}, Counts: votes, TotalVoters: &voters, Multiple: true}); err != nil {
			t.Fatal(err)
		}
	}
	var retained bool
	if err := pool.QueryRow(ctx, `SELECT completed_at IS NOT NULL AND payload @> '{"counts":[3,5],"totalVoters":6,"multiple":true}'::jsonb FROM settings_survey_poll WHERE poll_id=$1`, poll).Scan(&retained); err != nil || !retained {
		t.Fatalf("first result not retained: %v", err)
	}
	var count int
	var raw string
	err := pool.QueryRow(ctx, `SELECT count(*),min(payload::text) FROM outbox_event
 WHERE aggregate_id=$1 AND event_type='telegram.settings-survey-result'`, poll).Scan(&count, &raw)
	if err != nil || count != 1 {
		t.Fatalf("survey notifications=%d, error=%v", count, err)
	}
	var result struct {
		ChatID      int64
		Topic       int64
		Counts      []int
		TotalVoters int
		Multiple    bool
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.ChatID != id.Value || result.Topic != 43 || len(result.Counts) != 2 || result.Counts[0] != 3 || result.Counts[1] != 5 || result.TotalVoters != 6 || !result.Multiple {
		t.Fatalf("wrong survey result: %+v", result)
	}
}

func TestInitialSurveyClaimAndReplay(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	const raw = `{"chatId":-883,"setupKey":"1","options":["A","B"]}`
	if _, err := o.QueueSetupSurvey(ctx, id, "1", "not-json"); err == nil {
		t.Fatal("invalid outbox payload must roll back claim")
	}
	for _, want := range []bool{true, false} {
		added, err := o.QueueSetupSurvey(ctx, id, "1", raw)
		if err != nil || added != want {
			t.Fatalf("queue=%t want=%t err=%v", added, want, err)
		}
	}
	if err := o.TrackSettingsSurvey(ctx, "initial", id, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"1", "2"} {
		sent, err := o.SetupSurveySent(ctx, id, key)
		if err != nil || sent != (key == "1") {
			t.Fatalf("sent=%t key=%s err=%v", sent, key, err)
		}
	}
}

func TestDiscardOnlyReleasesUnsentSetupQuestionOnce(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	const raw = `{"chatId":-883,"setupKey":"1","options":["A","B"]}`
	queue := func(want bool) {
		t.Helper()
		if added, err := o.QueueSetupSurvey(ctx, id, "1", raw); err != nil || added != want {
			t.Fatalf("queued=%v expected=%v err=%v", added, want, err)
		}
	}
	getPending := func() common.OutboxMessage {
		t.Helper()
		msgs, err := o.Pending(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, msg := range msgs {
			if msg.Type == "telegram.setup-survey" {
				return msg
			}
		}
		t.Fatal("no pending initial survey")
		return common.OutboxMessage{}
	}
	discard := func(msg common.OutboxMessage) {
		t.Helper()
		if err := o.Discard(ctx, msg.ID, msg.OccurredAt, "stale"); err != nil {
			t.Fatal(err)
		}
	}
	queue(true)
	first := getPending()
	discard(first)
	queue(true)
	discard(first)
	queue(false)
	second := getPending()
	if first.ID == second.ID {
		t.Fatal("cancelled event was replayed")
	}
	if err := o.TrackSettingsSurvey(ctx, "sent", id, []byte(raw)); err != nil {
		t.Fatal(err)
	}
	discard(second)
	queue(false)
}

func TestSurveyRecoveryRequiresOriginalMessageAndOrder(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	if err := o.TrackSettingsSurvey(ctx, "recovery", id, []byte(`{"messageId":42,"options":["One","Two"]}`)); err != nil {
		t.Fatal(err)
	}
	good := common.SurveyClosure{PollID: "recovery", ChatID: id, MessageID: 42, Options: []string{"One", "Two"}, Counts: []int{2, 3}}
	for _, change := range []func(*common.SurveyClosure){
		func(x *common.SurveyClosure) { x.MessageID++ },
		func(x *common.SurveyClosure) { x.ChatID.Value++ },
		func(x *common.SurveyClosure) { x.Options = []string{"Two", "One"} },
		func(x *common.SurveyClosure) { x.Counts = []int{-1, 2} },
	} {
		x := good
		change(&x)
		if added, err := o.CompleteSettingsSurvey(ctx, x); err != nil || added {
			t.Fatalf("invalid result %v %v", added, err)
		}
	}
	for _, want := range []bool{true, false} {
		if added, err := o.CompleteSettingsSurvey(ctx, good); err != nil || added != want {
			t.Fatalf("recovery %v %v", added, err)
		}
	}
	if err := o.MarkSurveyResultSent(ctx, good.PollID, 88); err != nil {
		t.Fatal(err)
	}
	if sent, err := o.SurveyResultSent(ctx, good.PollID); err != nil || !sent {
		t.Fatalf("missing receipt %v", err)
	}
	var source string
	if err := pool.QueryRow(ctx, "SELECT payload->>'countsSource' FROM settings_survey_poll WHERE poll_id='recovery'").Scan(&source); err != nil || source != "telegram_reply" {
		t.Fatalf("source=%s err=%v", source, err)
	}
}

func TestSurveyHistorySurvivesQueueCleanup(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	run := func(stmt string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	reg := prometheus.NewRegistry()
	sampler := pg.NewStateSampler(reg, pool)
	check := func(overdue, missing int) {
		t.Helper()
		sampler.Sample(ctx)
		if _, ok := sampler.DeliveryHealth(); !ok {
			t.Fatal("sampler failed")
		}
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]int{"survey_overdue": overdue, "survey_summary_overdue": missing}
		for _, f := range families {
			if f.GetName() != "bot_database_state" {
				continue
			}
			for _, m := range f.Metric {
				key := m.Label[0].GetValue()
				if v, ok := want[key]; ok && m.GetGauge().GetValue() == float64(v) {
					delete(want, key)
				}
			}
		}
		if len(want) != 0 {
			t.Fatal("incorrect survey metrics", want)
		}
	}
	const data = `{"messageId":44,"question":"Poll","topic":8,"options":["One","Two"],"counts":[1,1],"totalVoters":2}`
	for _, key := range []string{"tracked", "archived", "open"} {
		if err := o.TrackSettingsSurvey(ctx, key, id, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	run("UPDATE settings_survey_poll SET completed_at=now()-interval '1 month' WHERE poll_id='archived'")
	run("UPDATE settings_survey_poll SET payload=payload||jsonb_build_object('closeDate',$1::bigint) WHERE poll_id='tracked'", time.Now().Add(-time.Hour).Unix())
	check(1, 0)
	reports, err := o.SurveyReports(ctx, id, 1, 0)
	if err != nil || len(reports) != 1 || reports[0].Completed || reports[0].TotalVoters != nil || len(reports[0].Counts) > 0 {
		t.Fatal("live counts must stay hidden", err)
	}
	total := 7
	closed, err := o.CompleteSettingsSurvey(ctx, common.SurveyClosure{PollID: "tracked", Options: []string{"One", "Two"}, Counts: []int{4, 3}, TotalVoters: &total})
	if err != nil || !closed {
		t.Fatal("failed to close", err)
	}
	check(0, 0)
	run("UPDATE settings_survey_poll SET completed_at=now()-interval '6 minutes' WHERE poll_id='tracked'")
	check(0, 1)
	run("UPDATE outbox_event SET next_attempt_at=now()+interval '1 hour' WHERE aggregate_id='tracked'")
	check(0, 0)
	run("UPDATE outbox_event SET attempts=1 WHERE aggregate_id='tracked'")
	check(0, 1)
	run("DELETE FROM outbox_event WHERE aggregate_id='tracked'")
	check(0, 1)
	for _, msg := range []int64{55, 66} {
		if err := o.MarkSurveyResultSent(ctx, "tracked", msg); err != nil {
			t.Fatal(err)
		}
	}
	check(0, 0)
	reports, err = o.SurveyReports(ctx, id, 3, 1)
	if err != nil || len(reports) != 2 || !reports[1].Archived || reports[1].Delivered {
		t.Fatal("missing archived poll", err)
	}
	r := reports[0]
	if !r.Completed || !r.Delivered || r.Archived || r.MessageID != 44 || r.ResultMessageID != 55 || r.Topic == nil || *r.Topic != 8 || r.CloseDate == 0 || r.TotalVoters == nil || *r.TotalVoters != 7 || len(r.Counts) != 2 || r.Counts[0] != 4 {
		t.Fatal("result metadata changed after cleanup")
	}
	if other, err := o.SurveyReports(ctx, common.ChatID{Value: -884}, 4, 0); err != nil || len(other) > 0 {
		t.Fatal("another group returned data")
	}
}

func TestSurveyClosureIssuesDoNotStoreUnverifiedVotes(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	const key = "test-options"
	if err := o.TrackSettingsSurvey(ctx, key, id, []byte(`{"messageId":42,"options":["One","Two"]}`)); err != nil {
		t.Fatal(err)
	}
	check := func(want string, closed bool) {
		t.Helper()
		reports, err := o.SurveyReports(ctx, id, 10, 0)
		if err != nil || len(reports) != 1 || reports[0].ClosureIssue != want || reports[0].Completed != closed {
			t.Fatal("unexpected closure state", want, err)
		}
		var hasTallies, hasIssue bool
		var jobs int
		err = pool.QueryRow(ctx, `SELECT payload ?| ARRAY['counts','totalVoters','countsSource'],payload ? 'rejectedAt',
        (SELECT count(*) FROM outbox_event WHERE aggregate_id=$1)
        FROM settings_survey_poll WHERE poll_id=$1`, key).Scan(&hasTallies, &hasIssue, &jobs)
		if err != nil || hasTallies != closed || hasIssue != (want != "" || closed) || (closed && jobs != 1) || (!closed && jobs != 0) {
			t.Fatal("partial choices stored or summary duplicated", err)
		}
	}
	total := 4
	result := common.SurveyClosure{PollID: key, Options: []string{"Two", "One"}, Counts: []int{1, 3}, TotalVoters: &total, ChatID: id, MessageID: 44}
	if applied, err := o.CompleteSettingsSurvey(ctx, result); err != nil || applied {
		t.Fatal("wrong reply accepted", err)
	}
	check("", false)
	for _, poll := range []string{"unknown", key, key} {
		if err := o.RecordIncompleteSurvey(ctx, poll); err != nil {
			t.Fatal(err)
		}
	}
	check("totals", false)
	result.ChatID = common.ChatID{}
	result.MessageID = 0
	if applied, err := o.CompleteSettingsSurvey(ctx, result); err != nil || applied {
		t.Fatal("wrong order accepted", err)
	}
	check("options", false)
	result.Options = []string{"One", "Two"}
	if applied, err := o.CompleteSettingsSurvey(ctx, result); err != nil || !applied {
		t.Fatal("valid result rejected", err)
	}
	if err := o.RecordIncompleteSurvey(ctx, key); err != nil {
		t.Fatal(err)
	}
	check("", true)
}
