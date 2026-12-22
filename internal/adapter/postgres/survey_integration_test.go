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
		if err := outbox.CompleteSettingsSurvey(ctx, poll, counts); err != nil {
			t.Fatal(err)
		}
	}
	for _, votes := range [][]int{{3, 5}, {0, 0}} {
		if err := outbox.CompleteSettingsSurvey(ctx, poll, votes); err != nil {
			t.Fatal(err)
		}
	}
	var retained bool
	if err := pool.QueryRow(ctx, "SELECT completed_at IS NOT NULL AND payload->'counts' = '[3,5]'::jsonb FROM settings_survey_poll WHERE poll_id=$1", poll).Scan(&retained); err != nil || !retained {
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
		ChatID int64
		Topic  int64
		Counts []int
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if result.ChatID != id.Value || result.Topic != 43 || len(result.Counts) != 2 || result.Counts[0] != 3 || result.Counts[1] != 5 {
		t.Fatalf("wrong survey result: %+v", result)
	}
}
