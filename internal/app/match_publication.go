package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

const noticeCutoff = 30 * time.Minute

const eventEveDelivered = "EVENT_EVE_DELIVERED"

// MatchPublication holds polls until the tournament's day-before announcement is delivered.
type MatchPublication struct {
	Eve         *EventEveScheduler
	Predictions *prediction.Service
	Metrics     *Metrics
}

// Publication reads are shared only within one sequential synchronization pass.
type publicationReadsKey struct{}
type publicationReads struct {
	events   map[common.EventID]*competition.Event
	matches  map[common.EventID][]competition.Match
	settings map[common.ChatID]*chat.Settings
}

func withPublicationReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicationReadsKey{}, &publicationReads{
		events:   map[common.EventID]*competition.Event{},
		matches:  map[common.EventID][]competition.Match{},
		settings: map[common.ChatID]*chat.Settings{},
	})
}

func (p *MatchPublication) settings(ctx context.Context, id common.ChatID) (*chat.Settings, error) {
	reads, _ := ctx.Value(publicationReadsKey{}).(*publicationReads)
	if reads != nil {
		if settings, ok := reads.settings[id]; ok {
			return settings, nil
		}
	}
	settings, err := p.Eve.ChatSettings.Find(ctx, id)
	if err == nil && reads != nil {
		reads.settings[id] = settings
	}
	return settings, err
}

func (p *MatchPublication) event(ctx context.Context, id common.EventID) (*competition.Event, error) {
	reads, _ := ctx.Value(publicationReadsKey{}).(*publicationReads)
	if reads != nil {
		if event, ok := reads.events[id]; ok {
			return event, nil
		}
	}
	event, err := p.Eve.Catalog.FindEvent(ctx, id)
	if err == nil && reads != nil {
		reads.events[id] = event
	}
	return event, err
}

func (p *MatchPublication) matches(ctx context.Context, id common.EventID) ([]competition.Match, error) {
	reads, _ := ctx.Value(publicationReadsKey{}).(*publicationReads)
	if reads != nil {
		if matches, ok := reads.matches[id]; ok {
			return matches, nil
		}
	}
	matches, err := p.Eve.Catalog.FindUnstartedMatchesForEvents(ctx, []common.EventID{id})
	if err == nil && reads != nil {
		reads.matches[id] = matches
	}
	return matches, err
}

func (p *MatchPublication) Allowed(ctx context.Context, match competition.Match, chatID common.ChatID) (bool, error) {
	settings, err := p.settings(ctx, chatID)
	if err != nil || settings == nil {
		return false, err
	}
	if settings.PublishMatchesImmediately {
		return true, nil
	}
	event, err := p.event(ctx, match.EventID)
	if err != nil || event == nil {
		return false, err
	}
	if event.Status != competition.EventUpcoming {
		return true, nil
	}
	delivered, err := p.Eve.Store.Claimed(ctx, chatID, eventEveDelivered, match.EventID.Value.String())
	if err != nil || delivered {
		return delivered, err
	}
	return p.insideWindow(ctx, match, *settings)
}

func (p *MatchPublication) insideWindow(ctx context.Context, match competition.Match, settings chat.Settings) (bool, error) {
	matches, err := p.matches(ctx, match.EventID)
	if err != nil {
		return false, err
	}
	first := match.ScheduledAt
	for _, m := range matches {
		if m.ScheduledAt != nil && (first == nil || m.ScheduledAt.Before(*first)) {
			first = m.ScheduledAt
		}
	}
	if first == nil || first.After(p.Eve.Clock.Now().Add(DefaultEventEveLead)) {
		return false, nil
	}
	// A delayed announcement must leave time for predictions.
	if !first.After(p.Eve.Clock.Now().Add(noticeCutoff)) {
		return true, nil
	}
	return p.afterNotice(ctx, settings, match.EventID, matches, *first)
}

func (p *MatchPublication) afterNotice(ctx context.Context, settings chat.Settings, eventID common.EventID, matches []competition.Match, first time.Time) (bool, error) {
	chatID := settings.ChatID
	wanted, err := (NotifyGate{Switches: p.Eve.Switches}).ChatWants(ctx, chatID, common.ChatNotifyEventEve)
	if err != nil {
		return false, err
	}
	subscribed, err := p.Eve.Subscriptions.Subscriptions(ctx, chatID)
	if err != nil {
		return false, err
	}
	followsEvent := slices.ContainsFunc(subscribed, func(sub subscription.EventSubscription) bool { return sub.EventID == eventID })
	if !wanted || !followsEvent || p.Eve.lead() < 0 {
		return true, nil
	}
	// Late subscriptions must still receive polls when the tomorrow notice no longer applies.
	queued, err := p.Eve.Store.Claimed(ctx, chatID, eventEveReportType, eventID.Value.String())
	if err != nil {
		return false, err
	}
	if !queued && first.Sub(p.Eve.Clock.Now()) < EventEveMinLead {
		return true, nil
	}
	upcoming := make([]competition.Match, 0, len(matches))
	for _, m := range matches {
		if m.ScheduledAt != nil && m.ScheduledAt.After(p.Eve.Clock.Now()) {
			upcoming = append(upcoming, m)
		}
	}
	if err := p.Eve.notifyIfDue(ctx, settings, eventID, upcoming, p.Eve.Clock.Now()); err != nil {
		return false, err
	}
	return false, nil
}

// EventEveDelivery releases polls only after the message has reached Telegram.
type EventEveDelivery struct {
	Publisher   common.OutboxPublisher
	Publication *MatchPublication
}

func (p *EventEveDelivery) Supports(kind string) bool { return p.Publisher.Supports(kind) }

func (p *EventEveDelivery) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.EventEveNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	if n.EventID == "" {
		return p.Publisher.Publish(ctx, message)
	}
	parsed, err := uuid.Parse(n.EventID)
	if err != nil {
		return fmt.Errorf("event eve tournament ID: %w", err)
	}
	eventID := common.EventID{Value: parsed}
	eve := p.Publication.Eve
	chatID := common.ChatID{Value: n.ChatID}
	delivered, err := eve.Store.Claimed(ctx, chatID, eventEveDelivered, n.EventID)
	if err != nil {
		return err
	}
	if !delivered {
		expired, err := p.noticeExpired(ctx, eventID)
		if err != nil {
			return err
		}
		if expired {
			return nil
		}
		if err := p.Publisher.Publish(ctx, message); err != nil {
			return err
		}
		if _, err := eve.Store.Claim(ctx, chatID, eventEveDelivered, n.EventID); err != nil {
			return err
		}
	}
	return p.release(ctx, chatID, eventID)
}

func (p *EventEveDelivery) release(ctx context.Context, chatID common.ChatID, eventID common.EventID) error {
	ctx = withPublicationReads(ctx)
	eve := p.Publication.Eve
	settings, err := eve.ChatSettings.Find(ctx, chatID)
	if err != nil || settings == nil || !settings.Active {
		return err
	}
	subscribed, err := eve.Subscriptions.SubscribedChats(ctx, eventID)
	if err != nil {
		return err
	}
	if !slices.Contains(subscribed, chatID) {
		return nil
	}
	matches, err := eve.Catalog.FindUnstartedMatchesForEvents(ctx, []common.EventID{eventID})
	if err != nil {
		return err
	}
	topic, err := eve.topic(ctx, *settings, eventID)
	if err != nil {
		return err
	}
	var failures []error
	for _, match := range matches {
		if !match.ParticipantsKnown() || match.ScheduledAt == nil || !match.ScheduledAt.After(eve.Clock.Now()) {
			continue
		}
		if _, _, err := p.Publication.Predictions.Ensure(ctx, match, chatID, topic); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (p *EventEveDelivery) noticeExpired(ctx context.Context, id common.EventID) (bool, error) {
	event, err := p.Publication.event(ctx, id)
	if err != nil || event == nil || event.Status != competition.EventUpcoming {
		return true, err
	}
	matches, err := p.Publication.matches(ctx, id)
	if err != nil {
		return false, err
	}
	cutoff := p.Publication.Eve.Clock.Now().Add(noticeCutoff)
	scheduled := false
	for _, m := range matches {
		if m.ScheduledAt != nil {
			scheduled = true
			if !m.ScheduledAt.After(cutoff) {
				return true, nil
			}
		}
	}
	return !scheduled, nil
}

type publicationStore interface {
	DuePollPublications(context.Context, time.Time, time.Time) ([]prediction.PollPublication, error)
	FindMatchesByIDs(context.Context, []common.MatchID) ([]competition.Match, error)
	PublicationCurrent(context.Context, time.Time, time.Time, competition.Match, prediction.PollPublication) (bool, error)
}

// Run independently of provider refreshes so a timeout cannot consume the voting window.
func (p *MatchPublication) Reconcile(ctx context.Context) {
	start := time.Now()
	var sent int
	acquired, err := p.Eve.Lock.Execute(ctx, "cs2predictor:repair-poll-publications", func(ctx context.Context) error {
		var err error
		sent, err = p.reconcile(ctx)
		return err
	})
	result := "success"
	if err != nil {
		p.Eve.Log.Warn("poll publication sweep failed", "error", err)
		result = "error"
	} else if !acquired {
		result = "skipped"
	}
	if p.Metrics != nil {
		p.Metrics.RecordBusiness("poll_repair", result, time.Since(start), sent)
		if sent > 0 {
			p.Metrics.PredictionPolls.WithLabelValues("created").Add(float64(sent))
		}
	}
}

func (p *MatchPublication) reconcile(ctx context.Context) (int, error) {
	store, ok := p.Eve.Catalog.(publicationStore)
	if !ok {
		return 0, nil
	}
	now := p.Eve.Clock.Now()
	due, err := store.DuePollPublications(ctx, now, now.Add(noticeCutoff))
	if err != nil || len(due) == 0 {
		return 0, err
	}
	ids := make([]common.MatchID, 0, len(due))
	for _, dst := range due {
		if len(ids) == 0 || ids[len(ids)-1] != dst.MatchID {
			ids = append(ids, dst.MatchID)
		}
	}
	matches, err := store.FindMatchesByIDs(ctx, ids)
	if err != nil {
		return 0, err
	}
	byID := make(map[common.MatchID]competition.Match, len(matches))
	for _, m := range matches {
		byID[m.ID] = m
	}
	ctx = withPublicationReads(ctx)
	var failures []error
	count := 0
	for _, dst := range due {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		m, present := byID[dst.MatchID]
		if !present {
			continue
		}
		created, err := p.reconcileOne(ctx, store, m, dst)
		if err != nil {
			failures = append(failures, err)
		}
		if created {
			count++
		}
	}
	return count, errors.Join(failures...)
}

func (p *MatchPublication) reconcileOne(ctx context.Context, store publicationStore, match competition.Match, dst prediction.PollPublication) (bool, error) {
	now := p.Eve.Clock.Now()
	current, err := store.PublicationCurrent(ctx, now, now.Add(noticeCutoff), match, dst)
	if err != nil || !current {
		return false, err
	}
	_, created, err := p.Predictions.Ensure(ctx, match, dst.ChatID, dst.TopicID)
	return created, err
}
