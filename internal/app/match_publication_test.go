package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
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
	calls   int
	fail    bool
	gateway *recordingGateway
	t       *testing.T
}

func (p *publicationPublisher) Supports(kind string) bool { return kind == "telegram.event-eve" }
func (p *publicationPublisher) Publish(context.Context, common.OutboxMessage) error {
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
