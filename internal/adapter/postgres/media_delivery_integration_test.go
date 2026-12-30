//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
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

func TestRecoverHLTVPublicationRequiresStoredRowsFromSuccessfulImport(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewEnrichmentRepository(pool)
	if _, err := pool.Exec(ctx, `
		INSERT INTO ranking_channel_state(source, channel, last_success_at, published_at)
		VALUES ('HLTV','APIFY','2026-12-01 01:14:55+00','2026-12-01 00:15:18+00');
		INSERT INTO ranking_source_channel(source, channel) VALUES ('HLTV','APIFY');
		INSERT INTO provider_sync_state(provider,last_success_at) VALUES ('HLTV','2026-12-01 01:14:56+00');
	`); err != nil {
		t.Fatal(err)
	}
	check := func(want *time.Time) {
		t.Helper()
		if err := repo.RecoverHLTVPublication(ctx); err != nil {
			t.Fatal(err)
		}
		state, err := repo.State(ctx, enrichment.SourceHLTV)
		if err != nil {
			t.Fatal(err)
		}
		got := state.AppliedPublishedAt
		if want == nil && got != nil || want != nil && (got == nil || !got.Equal(*want)) {
			t.Fatalf("applied date = %v, want %v", got, want)
		}
	}
	check(nil)
	if _, err := pool.Exec(ctx, `
		INSERT INTO team(id,game_id,provider_id,external_id,name)
		SELECT '33333333-3333-3333-3333-333333333333',g.id,p.id,'hltv-recovery-fixture','Recovery fixture'
		FROM game g CROSS JOIN data_provider p WHERE g.code='CS2' AND p.code='PANDASCORE';
		INSERT INTO team_ranking(team_id,source,global_rank,published_at,fetched_at)
		VALUES ('33333333-3333-3333-3333-333333333333','HLTV',1,'2026-12-01 00:15:18+00','2026-12-01 01:14:57+00');
	`); err != nil {
		t.Fatal(err)
	}
	check(nil)
	if _, err := pool.Exec(ctx, `UPDATE team_ranking SET fetched_at='2026-12-01 01:14:55.5+00' WHERE source='HLTV'`); err != nil {
		t.Fatal(err)
	}
	published := time.Date(2026, 12, 1, 0, 15, 18, 0, time.UTC)
	check(&published)
	newer := published.Add(time.Hour)
	if err := repo.UseRankingChannel(ctx, enrichment.SourceHLTV, "APIFY", &newer); err != nil {
		t.Fatal(err)
	}
	check(&newer)
}

func TestChatImagesDefaultToStillAndRespectOptOut(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	chats := pg.NewChatRepository(pool)
	id := common.ChatID{Value: -883}
	for _, want := range []bool{true, false} {
		for _, kind := range []common.ChatNotificationKind{common.ChatPollMedia, common.ChatVisualCards} {
			if !want {
				if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(kind), false); err != nil {
					t.Fatal(err)
				}
			}
			enabled, err := chats.NotifyEnabled(ctx, common.ScopeChat, id.Value, string(kind))
			if err != nil || enabled != want {
				t.Fatalf("incorrect effective switch for %s", kind)
			}
			subjects, err := chats.NotifySubjects(ctx, common.ScopeChat, string(kind), []int64{id.Value})
			if err != nil || (len(subjects) == 1) != want {
				t.Fatal("batch selection disagrees with effective setting")
			}
			prefs, err := chats.NotifySettings(ctx, common.ScopeChat, id.Value)
			if err != nil || common.ChatNotificationEnabled(prefs, kind) != want {
				t.Fatal("menu disagrees with effective setting")
			}
		}
		mode, err := chats.PollMediaMode(ctx, id)
		if err != nil || want && mode != "PHOTO" || !want && mode != "NONE" {
			t.Fatal("unexpected media mode")
		}
		if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatWidgetMotion), true); err != nil {
			t.Fatal(err)
		}
		unchanged, err := chats.PollMediaMode(ctx, id)
		if err != nil || mode != unchanged {
			t.Fatal("card motion changed poll settings")
		}
	}
}

func TestPublishedPostDeliveryIsAtomicAndScoped(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	repo := pg.NewTelegramMedia(pool)
	post := common.PublishedPost{Key: "match:fixture", ChatID: -883, TopicID: 5, MessageID: 73, Media: "rich_photo"}
	if err := repo.SavePostDelivery(ctx, "first", post); err != nil {
		t.Fatal(err)
	}
	if raw, err := repo.Delivery(ctx, "first"); err != nil || string(raw) != "{}" {
		t.Fatal("receipt missing or retained message contents")
	}
	post.MessageID = 99
	if err := repo.SavePostDelivery(ctx, "second", post); err != nil {
		t.Fatal(err)
	}
	stale := post
	stale.MessageID = 73
	if err := repo.SavePostDelivery(ctx, "first", stale); err != nil {
		t.Fatal(err)
	}
	if saved, err := repo.FindPost(ctx, stale); err != nil || saved != post {
		t.Fatal("replay overwrote newer binding")
	}
	for _, other := range []common.PublishedPost{
		{Key: "match:fixture", ChatID: -883, TopicID: 6},
		{Key: "match:fixture", ChatID: -884, TopicID: 5},
		{Key: "match:another", ChatID: -883, TopicID: 5},
	} {
		got, err := repo.FindPost(ctx, other)
		if err != nil || got.MessageID != 0 {
			t.Fatal("post crossed a chat, topic or poll")
		}
	}
	invalid := post
	invalid.ChatID = -884
	if err := repo.SavePostDelivery(ctx, "bad", invalid); err == nil {
		t.Fatal("missing parent allowed")
	}
	if raw, err := repo.Delivery(ctx, "bad"); err != nil || raw != nil {
		t.Fatal("transaction left a false receipt")
	}
}
