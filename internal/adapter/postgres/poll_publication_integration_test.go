//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

type publicationGateway struct {
	oddsTestGateway
	drafts []prediction.Poll
}

func (g *publicationGateway) Send(_ context.Context, p prediction.Poll) (prediction.SentPoll, error) {
	g.drafts = append(g.drafts, p)
	if len(g.drafts) == 1 {
		return prediction.SentPoll{}, errors.New("temporary failure")
	}
	return prediction.SentPoll{MessageID: 42, PollID: "published", TopicID: p.TopicID}, nil
}

func TestRepairPublicationRechecksAudienceAndFreezesSuccessfulAttempt(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	subs := pg.NewSubscriptionRepository(pool)
	id := common.ChatID{Value: -883}
	now := time.Now().UTC().Truncate(time.Second)
	clock := common.FixedClock(now)
	start := now.Add(30 * time.Minute)
	m.ScheduledAt = &start
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	sub := subscription.EventSubscription{ChatID: id, EventID: m.EventID, SubscribedAt: now, Active: true}
	subscribe := func() {
		t.Helper()
		if _, err := subs.Subscribe(ctx, sub); err != nil {
			t.Fatal(err)
		}
	}
	subscribe()
	due := func(n int) []prediction.PollPublication {
		t.Helper()
		rows, err := catalog.DuePollPublications(ctx, now, start)
		if err != nil || len(rows) != n {
			t.Fatalf("expected %d publications, got %d: %v", n, len(rows), err)
		}
		return rows
	}
	due(0)
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	before, err := catalog.DuePollPublications(ctx, now, start.Add(-time.Second))
	if err != nil || len(before) != 0 {
		t.Fatal("released before cutoff")
	}
	dst := due(1)[0]
	assertPollDeliveryState(t, ctx, pool, "poll_publication_missing_10m", 0)
	near := m
	soon := now.Add(8 * time.Minute)
	near.ScheduledAt = &soon
	if _, err := catalog.SaveMatch(ctx, near); err != nil {
		t.Fatal(err)
	}
	assertPollDeliveryState(t, ctx, pool, "poll_publication_missing_10m", 1)
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	checkDestination := func(topic *int64, want bool) {
		t.Helper()
		ok, err := catalog.AutomaticPublicationCurrent(ctx, m, id, topic)
		if err != nil {
			t.Fatal(err)
		}
		if ok != want {
			t.Fatal("cached publication destination stale")
		}
	}
	checkDestination(dst.TopicID, true)
	scope := func(match common.MatchID, until time.Time, allowed bool) {
		t.Helper()
		if _, err := pool.Exec(ctx, "UPDATE event_subscription SET poll_match_ids=ARRAY[$1::uuid],poll_until=$2 WHERE chat_id=$3 AND event_id=$4", match.Value, until, id.Value, m.EventID.Value); err != nil {
			t.Fatal(err)
		}
		checkDestination(dst.TopicID, allowed)
		if allowed {
			due(1)
		} else {
			due(0)
		}
	}
	scope(common.NewMatchID(), start, false)
	scope(m.ID, now.Add(-time.Minute), false)
	scope(m.ID, start, true)
	scope(common.NewMatchID(), start, false)
	subscribe()
	checkDestination(dst.TopicID, true)
	if err := subs.Unsubscribe(ctx, id, m.EventID); err != nil {
		t.Fatal(err)
	}
	if valid, err := catalog.PublicationCurrent(ctx, now, start, m, dst); err != nil || valid {
		t.Fatal("stale subscription allowed")
	}
	checkDestination(dst.TopicID, false)
	subscribe()
	if err := chats.SaveEventTopic(ctx, chat.EventTopic{ChatID: id, EventID: m.EventID, TopicID: 6}); err != nil {
		t.Fatal(err)
	}
	if valid, err := catalog.PublicationCurrent(ctx, now, start, m, dst); err != nil || valid {
		t.Fatal("stale topic allowed")
	}
	checkDestination(dst.TopicID, false)
	checkDestination(due(1)[0].TopicID, true)
	gateway := &publicationGateway{}
	lock := pg.NewClusterLock(pool)
	service := prediction.NewService(polls, gateway, clock)
	service.DeliveryLock = lock
	publication := app.MatchPublication{Eve: &app.EventEveScheduler{Clock: clock, Lock: lock, Log: slog.Default(), Catalog: catalog,
		ChatSettings: chats, Store: pg.NewScheduledReportRepository(pool)}, Predictions: service}
	service.PublicationAllowed = publication.Allowed
	if _, err := pool.Exec(ctx, "UPDATE event_subscription SET poll_match_ids=ARRAY[gen_random_uuid()],poll_until=$1", start); err != nil {
		t.Fatal(err)
	}
	if _, created, err := service.Ensure(ctx, m, id, nil); err != nil || created || len(gateway.drafts) != 0 {
		t.Fatal("unscoped fan-out bypassed match limit", err)
	}
	subscribe()
	publication.Reconcile(ctx)
	if len(gateway.drafts) != 1 || gateway.drafts[0].TopicID == nil || *gateway.drafts[0].TopicID != 6 {
		t.Fatal("first attempt missing or topic not applied")
	}
	var published *time.Time
	readTime := func() {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT published_at FROM match_poll").Scan(&published); err != nil {
			t.Fatal(err)
		}
	}
	readTime()
	if published != nil {
		t.Fatal("failed send counted as published")
	}
	t.Run("lost commit blocks duplicate delivery", func(t *testing.T) {
		pollID := gateway.drafts[0].ID
		rollback := errors.New("simulate save failure")
		var token string
		err := polls.WithPollLock(ctx, pollID, func(tx context.Context) error {
			var err error
			token, err = polls.ClaimMatchPoll(tx, pollID)
			if err != nil || token == "" {
				return errors.New("missing claim")
			}
			if err = polls.FinishMatchPoll(tx, pollID, token, true); err != nil {
				return err
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatal(err)
		}
		due(0)
		publication.Reconcile(ctx)
		if len(gateway.drafts) != 1 {
			t.Fatal("resent after lost commit")
		}
		other := pg.NewPredictionRepository(pool)
		if err := other.WithPollLock(ctx, pollID, func(tx context.Context) error {
			again, err := other.ClaimMatchPoll(tx, pollID)
			if again != "" {
				return errors.New("replacement acquired uncertain publication")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := other.FinishMatchPoll(ctx, pollID, "00000000-0000-0000-0000-000000000000", false); err == nil {
			t.Fatal("stale release succeeded")
		}
		due(0)
		if err := other.FinishMatchPoll(ctx, pollID, token, false); err != nil {
			t.Fatal(err)
		}
	})
	dst = due(1)[0]
	settings, err := chats.Find(ctx, id)
	if err != nil || settings == nil {
		t.Fatal("missing chat")
	}
	settings.PointsMode = competition.PointsSeries
	if _, err := chats.Save(ctx, *settings); err != nil {
		t.Fatal(err)
	}
	earlier := start.Add(-time.Minute)
	previous := m
	m.ScheduledAt = &earlier
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	if valid, err := catalog.PublicationCurrent(ctx, now, start, previous, dst); err != nil || valid {
		t.Fatal("old deadline accepted")
	}
	if err := chats.SaveEventTopic(ctx, chat.EventTopic{ChatID: id, EventID: m.EventID, TopicID: 9}); err != nil {
		t.Fatal(err)
	}
	publication.Reconcile(ctx)
	publication.Reconcile(ctx)
	if len(gateway.drafts) != 2 {
		t.Fatalf("got %d attempts", len(gateway.drafts))
	}
	readTime()
	if published == nil {
		t.Fatal("missing publication timestamp")
	}
	firstPublished := *published
	sent := gateway.drafts[1]
	if sent.ID != gateway.drafts[0].ID || sent.TopicID == nil || *sent.TopicID != 9 || !sent.ClosesAt.Equal(earlier) || sent.PointsMode != competition.PointsSeries {
		t.Fatal("stale retry")
	}
	due(0)
	settings.PointsMode = competition.PointsExact
	if _, err := chats.Save(ctx, *settings); err != nil {
		t.Fatal(err)
	}
	stored, err := polls.FindPoll(ctx, sent.ID)
	if err != nil || stored == nil || stored.PointsMode != competition.PointsSeries || stored.TelegramMessageID == nil {
		t.Fatal("published points mode changed")
	}
	if _, err := polls.SavePoll(ctx, *stored); err != nil {
		t.Fatal(err)
	}
	readTime()
	if published == nil || !published.Equal(firstPublished) {
		t.Fatal("publication timestamp changed")
	}
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET telegram_poll_id=NULL"); err != nil {
		t.Fatal(err)
	}
	due(0)
	if _, created, err := service.Ensure(ctx, m, id, nil); err != nil || created || len(gateway.drafts) != 2 {
		t.Fatal("resent a poll with an existing Telegram message")
	}
}

func TestPublicationSweepSkipsInactiveAndStaleFixtures(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	now := m.ScheduledAt.Add(-time.Minute)
	_, err := pool.Exec(ctx, `INSERT INTO chat_enabled_game(chat_id,game_id) SELECT id,(SELECT id FROM game WHERE code='CS2') FROM telegram_chat;
  INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) SELECT -883,id,now(),true FROM tournament_event`)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		sql  string
		want int
	}{
		{"SELECT 1", 1},
		{"UPDATE telegram_chat SET active=false", 0},
		{"UPDATE telegram_chat SET active=true;UPDATE esport_match SET actual_started_at=now()-interval '1 hour'", 0},
		{"UPDATE esport_match SET actual_started_at=NULL,status='RUNNING'", 0},
		{"UPDATE esport_match SET status='NOT_STARTED';UPDATE tournament_event SET status='FINISHED'", 0},
		{"UPDATE tournament_event SET status='RUNNING'", 1},
		{"DELETE FROM match_team WHERE position=2", 0},
	} {
		if _, err := pool.Exec(ctx, step.sql); err != nil {
			t.Fatal(err)
		}
		if rows, err := catalog.DuePollPublications(ctx, now, now.Add(time.Hour)); err != nil || len(rows) != step.want {
			t.Fatalf("eligible=%d want %d err=%v", len(rows), step.want, err)
		}
	}
}

func TestDeliveryRoleRechecksQueuedPoll(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	subs := pg.NewSubscriptionRepository(pool)
	id := common.ChatID{Value: -883}
	now := time.Now().UTC().Truncate(time.Second)
	clock := common.FixedClock(now)
	start := now.Add(20 * time.Minute)
	m.ScheduledAt = &start
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	subscribe := func() {
		if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: id, EventID: m.EventID, SubscribedAt: now, Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	subscribe()
	gateway := &publicationGateway{}
	outbox := pg.NewOutbox(pool)
	lock := pg.NewClusterLock(pool)
	delivery := prediction.NewService(polls, gateway, clock)
	publication := &app.MatchPublication{Eve: &app.EventEveScheduler{Clock: clock, Lock: lock, Log: slog.Default(), Catalog: catalog, ChatSettings: chats, Store: pg.NewScheduledReportRepository(pool)}, Predictions: delivery}
	delivery.PublicationAllowed, delivery.DeliveryLock = publication.Allowed, lock
	producer := prediction.NewService(polls, nil, clock)
	producer.PublicationAllowed, producer.DeliveryLock, producer.RequestPublication = publication.Allowed, lock, outbox.RequestMatchPoll
	for range 2 {
		if _, created, err := producer.Ensure(ctx, m, id, nil); err != nil || created {
			t.Fatal("producer sent poll", err)
		}
	}
	pending, err := outbox.Pending(ctx, 10)
	if err != nil || len(pending) != 1 || !publication.Supports(pending[0].Type) {
		t.Fatal("expected one publication request", len(pending), err)
	}
	msg := pending[0]
	if err := subs.Unsubscribe(ctx, id, m.EventID); err != nil {
		t.Fatal(err)
	}
	if err := publication.Publish(ctx, msg); err != nil || len(gateway.drafts) != 0 {
		t.Fatal("stale audience", err)
	}
	subscribe()
	if err := chats.SaveEventTopic(ctx, chat.EventTopic{ChatID: id, EventID: m.EventID, TopicID: 6}); err != nil {
		t.Fatal(err)
	}
	if err := publication.Publish(ctx, msg); err == nil || len(gateway.drafts) != 1 {
		t.Fatal("failed attempt not reported")
	}
	if err := publication.Publish(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if err := publication.Publish(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if len(gateway.drafts) != 2 || gateway.drafts[1].TopicID == nil || *gateway.drafts[1].TopicID != 6 {
		t.Fatal("duplicate send or stale topic")
	}
	if err := outbox.Published(ctx, msg.ID, msg.OccurredAt); err != nil {
		t.Fatal(err)
	}
	if err := outbox.RequestMatchPoll(ctx, m, id, nil); err != nil {
		t.Fatal(err)
	}
	if more, err := outbox.Pending(ctx, 10); err != nil || len(more) != 0 {
		t.Fatal("already delivered poll queued again", err)
	}
}
