//go:build integration

package postgres_test

import (
	"encoding/json"
	"testing"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/platform/common"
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
	if err := o.MarkSurveyResultSent(ctx, good.PollID); err != nil {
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
