//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
	"fmt"
	"testing"
	"time"
)

func TestAvailableEventsExcludeSubscriptionsBeforePagination(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	subs := pg.NewSubscriptionRepository(pool)
	id := common.ChatID{Value: -982}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Title: "Search", Locale: common.LocaleRU, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		game := competition.GameCS2
		if i == 11 {
			game = competition.GameDota2
		}
		event := competition.Event{ID: common.NewEventID(), Game: game, Name: fmt.Sprintf("Search event %02d", i), ExternalID: fmt.Sprintf("search-%d", i), Provider: "PANDASCORE", Status: competition.EventUpcoming, Tier: competition.TierS}
		if _, err := catalog.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		if i < 9 {
			if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: id, EventID: event.ID, Active: true, SubscribedAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}
	}
	found, err := catalog.AvailableEventPage(ctx, id, "Search", 0, 2, false, []competition.GameCode{competition.GameCS2})
	if err != nil || len(found) != 2 {
		t.Fatalf("available page: %+v %v", found, err)
	}
	for _, event := range found {
		if event.Game != competition.GameCS2 || (event.ExternalID != "search-9" && event.ExternalID != "search-10") {
			t.Fatalf("wrong available event: %+v", event)
		}
	}
	second, err := catalog.AvailableEventPage(ctx, id, "Search", 1, 1, true, []competition.GameCode{competition.GameCS2})
	if err != nil || len(second) != 1 || second[0].ID != found[1].ID {
		t.Fatal("incorrect offset after excluding subscriptions", err)
	}
	dota, err := catalog.AvailableEventPage(ctx, id, "Search", 0, 2, false, []competition.GameCode{competition.GameDota2})
	if err != nil || len(dota) != 1 || dota[0].Game != competition.GameDota2 {
		t.Fatalf("game separation: %+v %v", dota, err)
	}
}
