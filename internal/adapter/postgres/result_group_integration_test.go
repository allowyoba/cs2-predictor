//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/platform/common"
)

func TestGroupedDeliveriesStayScopedWhenTelegramReplacesPost(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	store := pg.NewTelegramMedia(pool)
	line := &common.ResultLine{First: "A", Second: "B", Score: "1:2", Time: time.Date(2026, 1, 1, 0, 45, 0, 0, time.FixedZone("test", 3*3600))}
	post := common.PublishedPost{ChatID: -883, TopicID: 5, Key: "match:1", MessageID: 73, Media: "rich_photo", Bucket: "day:a", Line: line}
	save := func(id string, entry common.PublishedPost) {
		t.Helper()
		if err := store.SavePostDelivery(ctx, id, entry); err != nil {
			t.Fatal(err)
		}
	}
	save("one", post)
	second := post
	second.Key = "match:2"
	save("two", second)
	other := post
	other.Key, other.TopicID = "match:3", 6
	save("three", other)
	other.Key, other.TopicID, other.Bucket = "match:4", 5, "day:b"
	save("four", other)
	replacement := post
	replacement.Replaces = 73
	replacement.MessageID = 99
	replacement.Line = &common.ResultLine{First: "A", Second: "B", Score: "2:1", Time: line.Time, Corrected: true}
	save("corrected", replacement)
	save("one", post)
	stored, err := store.FindPost(ctx, common.PublishedPost{ChatID: post.ChatID, TopicID: 5, Key: second.Key})
	if err != nil || stored.MessageID != 99 || stored.Line == nil || stored.Line.Time.Hour() != 0 {
		t.Fatal("sibling did not follow replacement or lost local time")
	}
	for _, msgID := range []int64{0, 99} {
		group, err := store.ResultGroup(ctx, common.PublishedPost{ChatID: post.ChatID, TopicID: 5, Bucket: post.Bucket, MessageID: msgID})
		if err != nil {
			t.Fatal(err)
		}
		if len(group) != 2 {
			t.Fatal("wrong number of scores")
		}
		for _, row := range group {
			if row.MessageID != 99 || row.Bucket != post.Bucket || row.Line.Corrected != (row.Key == post.Key) {
				t.Fatal("mixed corrections")
			}
		}
	}
	if group, err := store.ResultGroup(ctx, post); err != nil || len(group) != 0 {
		t.Fatal("old reference survived")
	}
	invalid := post
	invalid.Line = nil
	if err := store.SavePostDelivery(ctx, "invalid", invalid); err == nil {
		t.Fatal("invalid group accepted")
	}
	if raw, err := store.Delivery(ctx, "invalid"); err != nil || raw != nil {
		t.Fatal("false receipt after rollback")
	}
}
