//go:build integration

package postgres_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/platform/common"
)

func TestSingleSurveySerializesGroupConfirmations(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	o := pg.NewOutbox(pool)
	id := common.ChatID{Value: -883}
	queue := func(key string, topic int) (bool, error) {
		data := map[string]any{"chatId": id.Value, "topic": topic, "locale": "RU", "requestedBy": 77, "question": "Choose", "options": []string{"A", "B"}, "multiple": false, "setupKey": key}
		if key != "1" {
			data["questionKey"] = "1"
		}
		raw, _ := json.Marshal(data)
		return o.QueueSetupSurvey(ctx, id, key, string(raw))
	}
	var count atomic.Int32
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			key := fmt.Sprintf("s%012d", i)
			if i == 0 {
				key = "1"
			}
			ok, err := queue(key, 9)
			if err != nil {
				t.Error(err)
			}
			if ok {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatalf("queued %d simultaneous confirmations", count.Load())
	}
	pending, err := o.Pending(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatal("expected one job", err)
	}
	job := pending[0]
	var sent map[string]any
	if err := json.Unmarshal([]byte(job.Payload), &sent); err != nil {
		t.Fatal(err)
	}
	key := sent["setupKey"].(string)
	delete(sent, "requestedBy")
	delete(sent, "locale")
	sent["messageId"] = 42
	sent["closeDate"] = time.Now().Add(24 * time.Hour).Unix()
	raw, _ := json.Marshal(sent)
	if err := o.TrackSettingsSurvey(ctx, "example", id, raw); err != nil {
		t.Fatal(err)
	}
	if err := o.Published(ctx, job.ID, job.OccurredAt); err != nil {
		t.Fatal(err)
	}
	if ok, err := queue("s123456789012", 9); err != nil || ok {
		t.Fatal("same question was already open", err)
	}
	if ok, err := queue("s222222222222", 10); err != nil || !ok {
		t.Fatal("independent topic was blocked", err)
	}
	total := 4
	if ok, err := o.CompleteSettingsSurvey(ctx, common.SurveyClosure{PollID: "example", Options: []string{"A", "B"}, Counts: []int{2, 2}, TotalVoters: &total}); err != nil || !ok {
		t.Fatal("close", err)
	}
	if ok, err := queue(key, 9); err != nil || ok {
		t.Fatal("same button sent again after closure", err)
	}
	if ok, err := queue("s333333333333", 9); err != nil || !ok {
		t.Fatal("could not start a later ballot", err)
	}
	var scope int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM scheduled_report WHERE report_type='INITIAL_SURVEY' AND chat_id=$1`, id.Value).Scan(&scope); err != nil || scope != 3 {
		t.Fatal("duplicate claims remain", err)
	}
}
