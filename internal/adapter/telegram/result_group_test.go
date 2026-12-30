package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type resultGroupStub struct {
	postStoreStub
	items map[string]common.PublishedPost
}

func (s *resultGroupStub) FindPost(_ context.Context, post common.PublishedPost) (common.PublishedPost, error) {
	if row, ok := s.items[post.Key]; ok && row.TopicID == post.TopicID && row.ChatID == post.ChatID {
		return row, nil
	}
	return post, nil
}
func (s *resultGroupStub) ResultGroup(_ context.Context, post common.PublishedPost) ([]common.PublishedPost, error) {
	var group []common.PublishedPost
	for _, row := range s.items {
		if row.TopicID == post.TopicID && row.ChatID == post.ChatID && row.Bucket == post.Bucket {
			group = append(group, row)
		}
	}
	return group, nil
}
func (s *resultGroupStub) SavePostDelivery(_ context.Context, key string, post common.PublishedPost) error {
	s.items[post.Key] = post
	s.receipts[key] = true
	return nil
}

func TestResultGroupsReuseOnePostAndCorrectItAfterModeChange(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	h, chats := newTestHandler(t, srv)
	store := &resultGroupStub{postStoreStub: postStoreStub{receipts: map[string]bool{}}, items: map[string]common.PublishedPost{}}
	p := NewMatchResultPublisher(h.Client, chats, h.Texts, "")
	p.Receipts = store
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Active: true, Locale: common.LocaleEN, Timezone: "Europe/Moscow", NotificationMode: chat.NotifyCompact, ResultPlainText: true}
	ctx := t.Context()
	save := func() {
		t.Helper()
		if _, err := chats.Save(ctx, settings); err != nil {
			t.Fatal(err)
		}
	}
	save()
	event := uuid.NewString()
	start := time.Date(2026, time.March, 31, 20, 45, 0, 0, time.UTC)
	publish := func(poll string, minute int, score string, topic int64) {
		t.Helper()
		body, err := json.Marshal(common.MatchResultNotification{EventID: event, EventName: "Cup", ChatID: -1, TopicID: &topic, FirstTeam: "<" + poll + ">", SecondTeam: "B", Score: score, Format: "BO3"})
		if err != nil {
			t.Fatal(err)
		}
		msg := common.OutboxMessage{ID: uuid.New(), AggregateID: poll, Payload: string(body), OccurredAt: start.Add(time.Duration(minute) * time.Minute)}
		for range 2 {
			if err := p.Publish(ctx, msg); err != nil {
				t.Fatal(err)
			}
		}
	}
	publish("first", 0, "1:2", 7)
	publish("second", 10, "2:0", 7)
	publish("other", 11, "2:1", 6)
	publish("tomorrow", 16, "0:2", 7)
	settings.NotificationMode = chat.NotifyStandard
	settings.Timezone = "UTC"
	save()
	publish("first", 99, "2:1", 7)
	if len(*calls) != 5 {
		t.Fatal("duplicated group delivery")
	}
	for i, m := range []string{"sendMessage", "editMessageText", "sendMessage", "sendMessage", "editMessageText"} {
		if (*calls)[i]["__method"] != m {
			t.Fatalf("wrong delivery method at %d", i)
		}
	}
	text := stringValue((*calls)[4]["text"])
	for _, want := range []string{"31.03.2026", "23:45", "23:55", "&lt;first&gt;", "&lt;second&gt;", "2:1", "corrected"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %s", want)
		}
	}
	for _, gone := range []string{"other", "tomorrow", "1:2"} {
		if strings.Contains(text, gone) {
			t.Fatal("stale or foreign entry")
		}
	}
}

func TestGroupedResultBoundaries(t *testing.T) {
	n := common.MatchResultNotification{EventID: uuid.NewString()}
	settings := chat.Settings{Timezone: "Europe/Moscow", NotificationMode: chat.NotifyMinimal}
	start := time.Date(2026, 1, 5, 19, 45, 0, 0, time.UTC)
	same := resultBucket(n, settings, start)
	if same != resultBucket(n, settings, start.Add(time.Hour)) || same == resultBucket(n, settings, start.Add(2*time.Hour)) {
		t.Fatal("incorrect local day")
	}
	settings.NotificationMode = chat.NotifyCompact
	if resultBucket(n, settings, start) == resultBucket(n, settings, start.Add(time.Hour)) {
		t.Fatal("incorrect local hour")
	}
	var group []common.PublishedPost
	for i := range maxGroupedScores {
		group = append(group, common.PublishedPost{MessageID: 1, Key: fmt.Sprint(i), Line: &common.ResultLine{}, Bucket: "test", ChatID: -1})
	}
	next := common.PublishedPost{Key: "next", Line: &common.ResultLine{}, Bucket: "test", ChatID: -1}
	if entries, err := groupScores(&next, group); err != nil || len(entries) != 1 || next.MessageID != 0 {
		t.Fatal("did not start a fresh page")
	}
	next.TopicID = 8
	if _, err := groupScores(&next, group[:1]); err == nil {
		t.Fatal("cross-topic update")
	}
	n.MajorFinal = true
	if useResultGroup(n, common.PublishedPost{Key: "m"}, chat.NotifyCompact) {
		t.Fatal("lost split standings")
	}
}

func TestDetailedResultKeepsStatisticsAndMapScores(t *testing.T) {
	srv, calls := newRecordingServer(t)
	defer srv.Close()
	h, chats := newTestHandler(t, srv)
	id := common.ChatID{Value: -1}
	if _, err := chats.Save(t.Context(), chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, NotificationMode: chat.NotifyDetailed}); err != nil {
		t.Fatal(err)
	}
	p := NewMatchResultPublisher(h.Client, chats, h.Texts, "")
	n := common.MatchResultNotification{EventID: uuid.NewString(), ChatID: id.Value, FirstTeam: "A", SecondTeam: "B", Score: "2:1", MapScores: []string{"Example 13:8"}, Summary: &common.PredictionSummary{Votes: 17, Correct: 12, Exact: 7}}
	if err := p.sendResult(t.Context(), n, &common.PublishedPost{}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatal("unexpected message count")
	}
	body, _ := json.Marshal((*calls)[0])
	for _, part := range []string{"Predictions — 17", "Correct outcomes — 12", "Exact scores — 7", "Example 13:8"} {
		if !strings.Contains(string(body), part) {
			t.Fatal("detailed report is missing information")
		}
	}
}
