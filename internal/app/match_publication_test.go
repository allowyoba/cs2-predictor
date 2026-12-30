package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestMatchPublicationWindow(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                                                      string
		lead                                                      time.Duration
		immediate, muted, delivered, queued, running, followsOnly bool
		want                                                      bool
		notifications                                             int
	}{
		{name: "default holds distant tournament", lead: 48 * time.Hour},
		{name: "immediate opt out", lead: 48 * time.Hour, immediate: true, want: true},
		{name: "waits for delivery at boundary", lead: 24 * time.Hour, notifications: 1},
		{name: "waits for queued announcement", lead: 12 * time.Hour, queued: true},
		{name: "released tournament includes later rounds", lead: 72 * time.Hour, delivered: true, want: true},
		{name: "muted notice still delays polls", lead: 48 * time.Hour, muted: true},
		{name: "muted notice allows at window", lead: 24 * time.Hour, muted: true, want: true},
		{name: "late subscription", lead: time.Hour, want: true},
		{name: "late queued notice must arrive first", lead: time.Hour, queued: true},
		{name: "delayed announcement at cutoff", lead: noticeCutoff, queued: true, want: true},
		{name: "announcement before cutoff", lead: noticeCutoff + time.Second, queued: true},
		{name: "running tournament", lead: 48 * time.Hour, running: true, want: true},
		{name: "team follower does not get tournament notice", lead: 20 * time.Hour, followsOnly: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEveFixture(t, now, tc.lead)
			f.scheduler.ChatSettings.(*eveChats).settings[0].PublishMatchesImmediately = tc.immediate
			if tc.muted {
				f.scheduler.Switches = nil
			}
			if tc.followsOnly {
				f.scheduler.Subscriptions = &eveSubs{}
			}
			if tc.delivered {
				_, _ = f.store.Claim(context.Background(), f.chatID, eventEveDelivered, f.eventID.Value.String())
			}
			if tc.queued {
				_, _ = f.store.Claim(context.Background(), f.chatID, eventEveReportType, f.eventID.Value.String())
			}
			catalog := f.scheduler.Catalog.(*eveCatalog)
			if tc.running {
				e := catalog.events[f.eventID]
				e.Status = competition.EventRunning
				catalog.events[f.eventID] = e
			}
			p := &MatchPublication{Eve: f.scheduler}
			allowed, err := p.Allowed(context.Background(), catalog.matches[f.eventID][0], f.chatID)
			if err != nil || allowed != tc.want {
				t.Fatalf("allowed=%v err=%v, want %v", allowed, err, tc.want)
			}
			if len(f.outbox.sent) != tc.notifications {
				t.Fatalf("notifications=%d, want %d", len(f.outbox.sent), tc.notifications)
			}
		})
	}
}

type publicationPublisher struct {
	last    common.OutboxMessage
	calls   int
	fail    bool
	gateway *recordingGateway
	t       *testing.T
}

func (p *publicationPublisher) Supports(kind string) bool { return kind == "telegram.event-eve" }
func (p *publicationPublisher) Publish(_ context.Context, msg common.OutboxMessage) error {
	p.last = msg
	p.calls++
	if p.gateway.sent != 0 {
		p.t.Fatal("poll reached Telegram before the announcement")
	}
	if p.fail {
		return errors.New("Telegram unavailable")
	}
	return nil
}

type publicationSubs struct {
	*eveSubs
	chatID common.ChatID
}

func (s publicationSubs) SubscribedChats(context.Context, common.EventID) ([]common.ChatID, error) {
	return []common.ChatID{s.chatID}, nil
}

func TestEventEveDeliveryReleasesPollsAfterSuccessfulNoticeAndRetriesWithoutRepeatingIt(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	f := newEveFixture(t, now, 20*time.Hour)
	catalog := f.scheduler.Catalog.(*eveCatalog)
	at := now.Add(20 * time.Hour)
	m := syncMatch(f.eventID, &at)
	catalog.matches[f.eventID] = []competition.Match{m}
	f.scheduler.Subscriptions = publicationSubs{f.scheduler.Subscriptions.(*eveSubs), f.chatID}
	polls, gw := newMemPolls(), &recordingGateway{}
	service := prediction.NewService(polls, gw, fixedClock{now: now})
	policy := &MatchPublication{Eve: f.scheduler, Predictions: service}
	service.PublicationAllowed = policy.Allowed
	if _, created, err := service.Ensure(ctx, m, f.chatID, nil); err != nil || created {
		t.Fatalf("premature poll: created=%v err=%v", created, err)
	}
	if len(f.outbox.sent) != 1 {
		t.Fatal("announcement not queued")
	}
	n := f.outbox.sent[0]
	payload := mustPublicationPayload(t, n)
	publisher := &publicationPublisher{gateway: gw, t: t, fail: true}
	delivery := &EventEveDelivery{Publisher: publisher, Publication: policy}
	if err := delivery.Publish(ctx, common.OutboxMessage{Payload: payload}); err == nil {
		t.Fatal("delivery failure lost")
	}
	if gw.sent != 0 {
		t.Fatal("poll sent after failed notice")
	}
	publisher.fail = false
	polls.saveFail = true
	if err := delivery.Publish(ctx, common.OutboxMessage{Payload: payload}); err == nil {
		t.Fatal("poll storage failure lost")
	}
	polls.saveFail = false
	if err := delivery.Publish(ctx, common.OutboxMessage{Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if err := delivery.Publish(ctx, common.OutboxMessage{Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if publisher.calls != 2 || gw.sent != 1 {
		t.Fatalf("notice calls=%d, polls=%d", publisher.calls, gw.sent)
	}
}

func mustPublicationPayload(t *testing.T, n common.EventEveNotification) string {
	t.Helper()
	payload, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	return string(payload)
}

type countingPublicationCatalog struct {
	*eveCatalog
	reads int
}

func (c *countingPublicationCatalog) FindUnstartedMatchesForEvents(ctx context.Context, ids []common.EventID) ([]competition.Match, error) {
	c.reads++
	return c.eveCatalog.FindUnstartedMatchesForEvents(ctx, ids)
}
func TestPublicationSharesMatchesWithinOnePass(t *testing.T) {
	now := time.Now().UTC()
	f := newEveFixture(t, now, 48*time.Hour)
	catalog := &countingPublicationCatalog{eveCatalog: f.scheduler.Catalog.(*eveCatalog)}
	f.scheduler.Catalog = catalog
	p := &MatchPublication{Eve: f.scheduler}
	ctx := withPublicationReads(context.Background())
	match := catalog.matches[f.eventID][0]
	for range 5 {
		if allowed, err := p.Allowed(ctx, match, f.chatID); err != nil || allowed {
			t.Fatalf("allowed=%v err=%v", allowed, err)
		}
	}
	if catalog.reads != 1 {
		t.Fatalf("match reads=%d", catalog.reads)
	}
	if _, err := p.Allowed(withPublicationReads(context.Background()), match, f.chatID); err != nil {
		t.Fatal(err)
	}
	if catalog.reads != 2 {
		t.Fatal("next pass reused a stale snapshot")
	}
}

func TestSuppressLateTournamentAnnouncement(t *testing.T) {
	now := time.Now()
	f := newEveFixture(t, now, noticeCutoff)
	publisher := &publicationPublisher{gateway: &recordingGateway{}, t: t}
	d := &EventEveDelivery{Publisher: publisher, Publication: &MatchPublication{Eve: f.scheduler}}
	payload := mustPublicationPayload(t, common.EventEveNotification{EventID: f.eventID.Value.String(), ChatID: f.chatID.Value})
	if err := d.Publish(t.Context(), common.OutboxMessage{Payload: payload}); err != nil || publisher.calls != 0 {
		t.Fatalf("calls=%d err=%v", publisher.calls, err)
	}
}

type countingPublicationDestination struct {
	*eveChats
	finds, topics int
	fail          bool
}

func (d *countingPublicationDestination) Find(ctx context.Context, id common.ChatID) (*chat.Settings, error) {
	d.finds++
	if d.fail {
		return nil, errors.New("temporary")
	}
	return d.eveChats.Find(ctx, id)
}
func (d *countingPublicationDestination) EventTopic(ctx context.Context, id common.ChatID, event common.EventID) (*int64, error) {
	d.topics++
	if d.fail {
		return nil, errors.New("temporary")
	}
	return d.eveChats.EventTopic(ctx, id, event)
}

type countingPublicationSubscriptions struct {
	publicationSubs
	calls int
}

func (s *countingPublicationSubscriptions) SubscribedChats(ctx context.Context, event common.EventID) ([]common.ChatID, error) {
	s.calls++
	return s.publicationSubs.SubscribedChats(ctx, event)
}

type publicationGuard struct {
	*eveCatalog
	valid bool
	calls int
}

func (g *publicationGuard) AutomaticPublicationCurrent(context.Context, competition.Match, common.ChatID, *int64) (bool, error) {
	g.calls++
	return g.valid, nil
}

func TestPublicationCachesSuccessfulReadsButRechecksAudience(t *testing.T) {
	f := newEveFixture(t, time.Now(), 48*time.Hour)
	settings := chat.Settings{ChatID: f.chatID, Active: true, PublishMatchesImmediately: true}
	lookup := &countingPublicationDestination{eveChats: &eveChats{settings: []chat.Settings{settings}, topics: map[common.EventID]int64{}}, fail: true}
	subs := &countingPublicationSubscriptions{publicationSubs: publicationSubs{f.scheduler.Subscriptions.(*eveSubs), f.chatID}}
	guard := &publicationGuard{eveCatalog: f.scheduler.Catalog.(*eveCatalog), valid: true}
	f.scheduler.Catalog = guard
	f.scheduler.ChatSettings = lookup
	p := MatchPublication{Eve: f.scheduler}
	match := guard.matches[f.eventID][0]
	ctx := withPublicationReads(t.Context())
	if _, err := publicationChat(ctx, lookup, f.chatID); err == nil {
		t.Fatal("lost read error")
	}
	if _, err := publicationTopic(ctx, lookup, settings, f.eventID); err == nil {
		t.Fatal("lost topic error")
	}
	lookup.fail = false
	for range 20 {
		ids, err := publicationSubscribers(ctx, subs, f.eventID)
		if err != nil || len(ids) != 1 {
			t.Fatal("missing subscriber")
		}
		cfg, err := publicationChat(ctx, lookup, ids[0])
		if err != nil || cfg == nil {
			t.Fatal("failed lookup poisoned next read")
		}
		if topic, err := publicationTopic(ctx, lookup, *cfg, f.eventID); err != nil || topic != nil {
			t.Fatal("expected general chat")
		}
		if ok, err := p.Allowed(ctx, match, f.chatID); err != nil || !ok {
			t.Fatal("expected current destination")
		}
	}
	if lookup.finds != 2 || lookup.topics != 2 || subs.calls != 1 || guard.calls != 20 {
		t.Fatalf("reads %d %d %d, guards %d", lookup.finds, lookup.topics, subs.calls, guard.calls)
	}
	guard.valid = false
	lookup.eveChats.topics[f.eventID] = 17
	if ok, err := p.Allowed(ctx, match, f.chatID); err != nil || ok {
		t.Fatal("stale fan-out allowed")
	}
	if topic, err := publicationTopic(ctx, lookup, settings, f.eventID); err != nil || topic == nil || *topic != 17 {
		t.Fatal("destination not invalidated")
	}
	lookup.eveChats.topics[f.eventID] = 18
	if topic, err := publicationTopic(withPublicationReads(t.Context()), lookup, settings, f.eventID); err != nil || topic == nil || *topic != 18 {
		t.Fatal("stale topic in next pass")
	}
}

func TestEventEveChecksEveryDestinationAfterInvalidation(t *testing.T) {
	now := time.Now()
	f := newEveFixture(t, now, 20*time.Hour)
	guard := &publicationGuard{eveCatalog: f.scheduler.Catalog.(*eveCatalog)}
	f.scheduler.Catalog = guard
	at := now.Add(20 * time.Hour)
	guard.matches[f.eventID] = []competition.Match{syncMatch(f.eventID, &at), syncMatch(f.eventID, &at)}
	f.scheduler.Subscriptions = publicationSubs{f.scheduler.Subscriptions.(*eveSubs), f.chatID}
	gw := &recordingGateway{}
	service := prediction.NewService(newMemPolls(), gw, fixedClock{now: now})
	policy := &MatchPublication{Eve: f.scheduler, Predictions: service}
	service.PublicationAllowed = policy.Allowed
	d := EventEveDelivery{Publication: policy}
	if err := d.release(t.Context(), f.chatID, f.eventID); err != nil {
		t.Fatal(err)
	}
	if guard.calls != 2 || gw.sent != 0 {
		t.Fatal("invalid destination reused after first rejected match")
	}
}

func TestEventEveRefreshAfterQuietHours(t *testing.T) {
	now := time.Date(2026, 11, 2, 2, 0, 0, 0, time.UTC)
	f := newEveFixture(t, now, 12*time.Hour)
	f.scheduler.Dispatch(t.Context())
	if len(f.outbox.sent) != 1 {
		t.Fatal("notice not enqueued")
	}
	old := common.OutboxMessage{Payload: mustPublicationPayload(t, f.outbox.sent[0])}
	dest := f.scheduler.ChatSettings.(*eveChats)
	dest.topics[f.eventID] = 17
	dest.settings[0].Timezone = "Europe/Moscow"
	catalog := f.scheduler.Catalog.(*eveCatalog)
	catalog.matches[f.eventID] = []competition.Match{match(f.eventID, now.Add(27*time.Hour), "Later", "Teams"), match(f.eventID, now.Add(26*time.Hour), "New", "Opening")}
	publisher := &publicationPublisher{gateway: &recordingGateway{}, t: t}
	delivery := EventEveDelivery{Publisher: publisher, Publication: &MatchPublication{Eve: f.scheduler}}
	var wait *common.DeferredError
	if err := delivery.Publish(t.Context(), old); !errors.As(err, &wait) || wait.HoldRecipient || !wait.Until.Equal(now.Add(noticeCutoff)) || publisher.calls != 0 {
		t.Fatal("postponed release blocked chat or published too early")
	}
	f.scheduler.Clock = fixedClock{now: now.Add(6 * time.Hour)}
	if err := delivery.Publish(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	var got common.EventEveNotification
	if err := json.Unmarshal([]byte(publisher.last.Payload), &got); err != nil {
		t.Fatal(err)
	}
	if got.TopicID == nil || *got.TopicID != 17 || got.StartsAt != "03.11 07:00" || got.FirstDayMatches != 2 || len(got.Matches) != 2 || got.Matches[0].FirstTeam != "New" {
		t.Fatal("stale schedule or destination after quiet window")
	}
	if err := delivery.Publish(t.Context(), old); err != nil || publisher.calls != 1 {
		t.Fatal("duplicate announcement")
	}
}

func TestEventEveSkipsInvalidatedNotice(t *testing.T) {
	now := time.Date(2026, 11, 2, 2, 0, 0, 0, time.UTC)
	for _, tc := range []string{"inactive", "subscription", "notifications", "game", "started", "cutoff", "disabled"} {
		t.Run(tc, func(t *testing.T) {
			f := newEveFixture(t, now, 12*time.Hour)
			f.scheduler.Dispatch(t.Context())
			if len(f.outbox.sent) != 1 {
				t.Fatal("notice not enqueued")
			}
			old := common.OutboxMessage{Payload: mustPublicationPayload(t, f.outbox.sent[0])}
			dest := f.scheduler.ChatSettings.(*eveChats)
			catalog := f.scheduler.Catalog.(*eveCatalog)
			switch tc {
			case "inactive":
				dest.settings[0].Active = false
			case "subscription":
				f.scheduler.Subscriptions = &eveSubs{}
			case "notifications":
				f.scheduler.Switches = nil
			case "game":
				dest.settings[0].EnabledGames = []competition.GameCode{competition.GameDota2}
			case "started":
				catalog.matches[f.eventID][0].ActualStartedAt = &now
			case "cutoff":
				f.scheduler.Clock = fixedClock{now: now.Add(12*time.Hour - noticeCutoff)}
			case "disabled":
				f.scheduler.Lead = -1
			}
			publisher := &publicationPublisher{gateway: &recordingGateway{}, t: t}
			delivery := EventEveDelivery{Publisher: publisher, Publication: &MatchPublication{Eve: f.scheduler}}
			if err := delivery.Publish(t.Context(), old); err != nil || publisher.calls != 0 {
				t.Fatalf("invalid notice sent: %v", err)
			}
			if sent, _ := f.store.Claimed(t.Context(), f.chatID, eventEveDelivered, f.eventID.Value.String()); sent {
				t.Fatal("skipped announcement recorded as delivered")
			}
		})
	}
}

func TestFailedNoticeCannotBlockFirstPollPastCutoff(t *testing.T) {
	now := time.Now().UTC()
	f := newEveFixture(t, now, 12*time.Hour)
	at := now.Add(12 * time.Hour)
	m := syncMatch(f.eventID, &at)
	f.scheduler.Catalog.(*eveCatalog).matches[f.eventID] = []competition.Match{m}
	f.scheduler.Dispatch(t.Context())
	if len(f.outbox.sent) != 1 {
		t.Fatal("notice not enqueued")
	}
	gw := &recordingGateway{}
	cutoff := fixedClock{now: at.Add(-noticeCutoff)}
	service := prediction.NewService(newMemPolls(), gw, cutoff)
	policy := &MatchPublication{Eve: f.scheduler, Predictions: service}
	service.PublicationAllowed = policy.Allowed
	publisher := &publicationPublisher{gateway: gw, t: t, fail: true}
	delivery := EventEveDelivery{Publisher: publisher, Publication: policy}
	msg := common.OutboxMessage{Payload: mustPublicationPayload(t, f.outbox.sent[0])}
	if err := delivery.Publish(t.Context(), msg); err == nil {
		t.Fatal("failure lost")
	}
	f.scheduler.Clock = cutoff
	for range 2 {
		if _, _, err := service.Ensure(t.Context(), m, f.chatID, nil); err != nil {
			t.Fatal(err)
		}
		if err := delivery.Publish(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
	}
	if gw.sent != 1 || publisher.calls != 1 {
		t.Fatalf("polls %d, notices %d", gw.sent, publisher.calls)
	}
}
