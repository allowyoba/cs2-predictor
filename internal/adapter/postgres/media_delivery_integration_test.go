//go:build integration

package postgres_test

import (
	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/platform/common"
	"encoding/json"
	"testing"
	"time"
)

func TestNormalizedMediaSettingsAndChannelState(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	id := common.ChatID{Value: -884}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Title: "media", Active: true, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetPollMediaMode(ctx, id, "ANIMATION"); err != nil {
		t.Fatal(err)
	}
	prefs, err := chats.NotifySettings(ctx, common.ScopeChat, id.Value)
	if err != nil || !prefs["poll_media"] || prefs["widget_motion"] {
		t.Fatalf("poll mode changed result animation: %v %v", prefs, err)
	}
	if err := chats.MigrateChatID(ctx, id, common.ChatID{Value: -885}); err != nil {
		t.Fatal(err)
	}
	mode, err := chats.PollMediaMode(ctx, common.ChatID{Value: -885})
	if err != nil || mode != "ANIMATION" {
		t.Fatalf("media mode lost on migration: %s %v", mode, err)
	}
	files := pg.NewTelegramMedia(pool)
	if err := files.SaveMediaFile(ctx, "key", 123, "animation", "telegram-file"); err != nil {
		t.Fatal(err)
	}
	if file, err := files.FindMediaFile(ctx, "key", 456, "animation"); err != nil || file != "" {
		t.Fatalf("file leaked across bots: %s %v", file, err)
	}
	if err := files.SaveMediaFile(ctx, "key", 123, "animation", ""); err != nil {
		t.Fatal(err)
	}
	if file, err := files.FindMediaFile(ctx, "key", 123, "animation"); err != nil || file != "" {
		t.Fatalf("invalid cache not cleared: %s %v", file, err)
	}
	if err := files.SaveDelivery(ctx, "event", json.RawMessage(`{"message_id":42}`)); err != nil {
		t.Fatal(err)
	}
	if err := files.SaveDelivery(ctx, "event", json.RawMessage(`{"message_id":43}`)); err != nil {
		t.Fatal(err)
	}
	raw, err := files.Delivery(ctx, "event")
	var receipt map[string]int
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt["message_id"] != 42 {
		t.Fatal("delivery receipt overwritten")
	}
	channels := pg.NewEnrichmentRepository(pool)
	published := time.Now().UTC()
	if err := channels.RecordRankingChannel(ctx, enrichment.SourceValveVRS, "GITHUB", &published, ""); err != nil {
		t.Fatal(err)
	}
	if err := channels.RecordRankingChannel(ctx, enrichment.SourceValveVRS, "APIFY", nil, "unavailable"); err != nil {
		t.Fatal(err)
	}
	if err := channels.UseRankingChannel(ctx, enrichment.SourceValveVRS, "GITHUB", &published); err != nil {
		t.Fatal(err)
	}
	if err := channels.RecordSuccess(ctx, enrichment.SourceValveVRS); err != nil {
		t.Fatal(err)
	}
	state, err := channels.State(ctx, enrichment.SourceValveVRS)
	if err != nil || len(state.Channels) != 2 || state.ActiveChannel != "GITHUB" || state.ConsecutiveFailures != 0 || state.Channels[0].Failures != 1 {
		t.Fatalf("channel state lost: %+v %v", state, err)
	}
	older := published.Add(-24 * time.Hour)
	if err := channels.RecordRankingChannel(ctx, enrichment.SourceValveVRS, "APIFY", &older, ""); err != nil {
		t.Fatal(err)
	}
	if err := channels.UseRankingChannel(ctx, enrichment.SourceValveVRS, "APIFY", &older); err != nil {
		t.Fatal(err)
	}
	state, err = channels.State(ctx, enrichment.SourceValveVRS)
	if err != nil || state.ActiveChannel != "GITHUB" {
		t.Fatalf("older channel displaced the active channel: %+v, %v", state, err)
	}
	for i, at := range []time.Time{published, older, {}} {
		rank := 10 + i
		if err := channels.SaveSnapshot(ctx, []enrichment.RankedTeam{{
			Identity: enrichment.TeamIdentity{Name: "Fixture"}, Source: enrichment.SourceValveVRS,
			GlobalRank: &rank, PublishedAt: at,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := channels.AllSnapshot(ctx, enrichment.SourceValveVRS)
	if err != nil || len(snapshot) != 1 || snapshot[0].GlobalRank == nil || *snapshot[0].GlobalRank != 10 {
		t.Fatalf("snapshot rank was overwritten by older or undated data: %+v, %v", snapshot, err)
	}

	if err := pg.NewRetentionRepository(pool).DeleteUnusedMedia(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRetentionKeepsReceiptsForReplayableResults(t *testing.T) {
	pool, ctx := newTestPool(t)
	if _, err := pool.Exec(ctx, `
		WITH events AS (
			INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,published_at,attempts)
			VALUES ('00000000-0000-0000-0000-000000000001','MATCH_POLL','1','telegram.match-result','{}',now(),NULL,$1),
			       ('00000000-0000-0000-0000-000000000002','MATCH_POLL','2','telegram.match-result','{}',now(),now(),0)
			RETURNING id
		)
		INSERT INTO telegram_delivery_receipt(delivery_key,response,created_at)
		SELECT id::text,'{}'::jsonb,now()-interval '91 days' FROM events
		UNION ALL SELECT 'orphan','{}',now()-interval '91 days'`, common.OutboxMaxAttempts); err != nil {
		t.Fatal(err)
	}
	if err := pg.NewRetentionRepository(pool).DeleteUnusedMedia(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	var key string
	if err := pool.QueryRow(ctx, "SELECT count(*), coalesce(min(delivery_key),'') FROM telegram_delivery_receipt").Scan(&count, &key); err != nil {
		t.Fatal(err)
	}
	if count != 1 || key != "00000000-0000-0000-0000-000000000001" {
		t.Fatalf("remaining receipts: count=%d, first key=%q", count, key)
	}
}
