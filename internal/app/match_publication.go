package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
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
type publicationPair struct {
	chat  common.ChatID
	event common.EventID
}
type publicationReads struct {
	events      map[common.EventID]*competition.Event
	matches     map[common.EventID][]competition.Match
	settings    map[common.ChatID]*chat.Settings
	topics      map[publicationPair]*int64
	subscribers map[common.EventID][]common.ChatID
	delivered   map[publicationPair]bool
}

func withPublicationReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicationReadsKey{}, &publicationReads{
		events:      map[common.EventID]*competition.Event{},
		matches:     map[common.EventID][]competition.Match{},
		settings:    map[common.ChatID]*chat.Settings{},
		topics:      map[publicationPair]*int64{},
		subscribers: map[common.EventID][]common.ChatID{},
		delivered:   map[publicationPair]bool{},
	})
}

func publicationChat(ctx context.Context, lookup EventTopicLookup, id common.ChatID) (*chat.Settings, error) {
	reads, _ := ctx.Value(publicationReadsKey{}).(*publicationReads)
	if reads != nil {
		if settings, ok := reads.settings[id]; ok {
			return settings, nil
		}
	}
	settings, err := lookup.Find(ctx, id)
	if err == nil && reads != nil {
		reads.settings[id] = settings
	}
	return settings, err
}

func publicationTopic(ctx context.Context, lookup EventTopicLookup, settings chat.Settings, event common.EventID) (*int64, error) {
	if lookup == nil {
		return settings.DefaultTopicID, nil
	}
	reads, _ := ctx.Value(publicationReadsKey{}).(*publicationReads)
	key := publicationPair{settings.ChatID, event}
	if reads != nil {
		if topic, ok := reads.topics[key]; ok {
			return topic, nil
		}
	}
	topic, err := lookup.EventTopic(ctx, settings.ChatID, event)
	if err != nil {
		return nil, err
	}
	if topic == nil {
		topic = settings.DefaultTopicID
	}
	if reads != nil {
		reads.topics[key] = topic
	}
	return topic, nil
}

func publicationSubscribers(ctx context.Context, repo subscription.Repository, event common.EventID) ([]common.ChatID, error) {
	reads, _ := ctx.Value(publicationReadsKey{}).(*publicationReads)
	if reads != nil {
		if ids, ok := reads.subscribers[event]; ok {
			return ids, nil
		}
	}
	ids, err := repo.SubscribedChats(ctx, event)
	if reads != nil && err == nil {
		reads.subscribers[event] = ids
	}
	return ids, err
}

// A cached fan-out list is only a candidate list. Recheck before creating each new poll.
func (p *MatchPublication) destinationCurrent(ctx context.Context, m competition.Match, id common.ChatID) (bool, error) {
	guard, ok := p.Eve.Catalog.(interface {
		AutomaticPublicationCurrent(context.Context, competition.Match, common.ChatID, *int64) (bool, error)
	})
	if !ok {
		return true, nil
	}
	settings, err := publicationChat(ctx, p.Eve.ChatSettings, id)
	if err != nil || settings == nil {
		return false, err
	}
	topic, err := publicationTopic(ctx, p.Eve.ChatSettings, *settings, m.EventID)
	if err != nil {
		return false, err
	}
	valid, err := guard.AutomaticPublicationCurrent(ctx, m, id, topic)
	reads, _ := ctx.Value(publicationReadsKey{}).(*publicationReads)
	if reads != nil && (!valid || err != nil) {
		key := publicationPair{id, m.EventID}
		delete(reads.topics, key)
		delete(reads.settings, id)
		delete(reads.subscribers, m.EventID)
	}
	return valid, err
}

func (p *MatchPublication) announced(ctx context.Context, key publicationPair) (bool, error) {
	reads, _ := ctx.Value(publicationReadsKey{}).(*publicationReads)
	if reads != nil && reads.delivered[key] {
		return true, nil
	}
	sent, err := p.Eve.Store.Claimed(ctx, key.chat, eventEveDelivered, key.event.Value.String())
	if reads != nil && sent && err == nil {
		reads.delivered[key] = true
	}
	return sent, err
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
	if ok, err := p.destinationCurrent(ctx, match, chatID); err != nil || !ok {
		return false, err
	}
	settings, err := publicationChat(ctx, p.Eve.ChatSettings, chatID)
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
	delivered, err := p.announced(ctx, publicationPair{chatID, match.EventID})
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
	notify, err := p.Eve.notifySubscriber(ctx, chatID, eventID)
	if err != nil {
		return false, err
	}
	if !notify {
		return true, nil
	}
	queued, err := p.Eve.Store.Claimed(ctx, chatID, eventEveReportType, eventID.Value.String())
	if err != nil {
		return false, err
	}
	if queued {
		return false, nil
	}
	if first.Sub(p.Eve.Clock.Now()) < EventEveMinLead {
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
		n.EventID = message.AggregateID
		if n.EventID == "" {
			return nil
		}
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
		fresh, err := p.currentNotice(ctx, chatID, eventID)
		if err != nil || fresh == nil {
			return err
		}
		payload, err := json.Marshal(fresh)
		if err != nil {
			return err
		}
		message.Payload = string(payload)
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
	var failures []error
	for _, match := range matches {
		if !match.ParticipantsKnown() || match.ScheduledAt == nil || !match.ScheduledAt.After(eve.Clock.Now()) {
			continue
		}
		settings, err := publicationChat(ctx, eve.ChatSettings, chatID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if settings == nil || !settings.Active {
			break
		}
		topic, err := eve.topic(ctx, *settings, eventID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if _, _, err := p.Publication.Predictions.Ensure(ctx, match, chatID, topic); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// The outbox payload can predate a quiet window or a schedule correction.
func (p *EventEveDelivery) currentNotice(ctx context.Context, chatID common.ChatID, id common.EventID) (*common.EventEveNotification, error) {
	eve := p.Publication.Eve
	event, err := eve.Catalog.FindEvent(ctx, id)
	if err != nil || event == nil || event.Status != competition.EventUpcoming || eve.lead() < 0 {
		return nil, err
	}
	settings, err := eve.ChatSettings.Find(ctx, chatID)
	if err != nil || settings == nil || !settings.Active || !settings.GameEnabled(event.Game) {
		return nil, err
	}
	ok, err := eve.notifySubscriber(ctx, chatID, id)
	if err != nil || !ok {
		return nil, err
	}
	upcoming, err := eve.noticeMatches(ctx, id)
	if err != nil || len(upcoming) == 0 {
		return nil, err
	}
	fresh, err := eve.build(ctx, *settings, *event, upcoming)
	if err != nil || !upcoming[0].ScheduledAt.After(eve.Clock.Now().Add(noticeCutoff)) {
		return nil, err
	}
	return &fresh, nil
}

func (s *EventEveScheduler) noticeMatches(ctx context.Context, id common.EventID) ([]competition.Match, error) {
	matches, err := s.Catalog.FindUnstartedMatchesForEvents(ctx, []common.EventID{id})
	if err != nil {
		return nil, err
	}
	now := s.Clock.Now()
	cutoff := now.Add(noticeCutoff)
	upcoming := make([]competition.Match, 0, len(matches))
	for _, m := range matches {
		if m.ActualStartedAt != nil && !m.ActualStartedAt.After(now) {
			return nil, nil
		}
		if m.ScheduledAt == nil {
			continue
		}
		if !m.ScheduledAt.After(cutoff) {
			return nil, nil
		}
		upcoming = append(upcoming, m)
	}
	if len(upcoming) == 0 {
		return nil, common.Deferred(cutoff, "waiting for tournament schedule")
	}
	sortOpeningMatches(upcoming)
	if at := upcoming[0].ScheduledAt.Add(-s.lead()); at.After(now) {
		if at.After(cutoff) {
			at = cutoff
		}
		return nil, common.Deferred(at, "tournament rescheduled")
	}
	return upcoming, nil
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
		var repairErr error
		if p.Predictions != nil {
			sent, repairErr = p.Predictions.RecoverPublications(ctx)
		}
		created, err := p.reconcile(ctx)
		sent += created
		return errors.Join(err, repairErr)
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

func (p *MatchPublication) Supports(kind string) bool { return kind == "telegram.match-poll" }

func (p *MatchPublication) Publish(ctx context.Context, msg common.OutboxMessage) error {
	var request struct {
		Version int    `json:"version"`
		ChatID  int64  `json:"chatId"`
		TopicID *int64 `json:"topicId"`
	}
	id, err := uuid.Parse(msg.AggregateID)
	if err != nil || json.Unmarshal([]byte(msg.Payload), &request) != nil || request.Version != 1 || request.ChatID == 0 {
		return errors.New("invalid match poll request")
	}
	return p.deliverRequest(ctx, common.MatchID{Value: id}, common.ChatID{Value: request.ChatID}, request.TopicID)
}

func (p *MatchPublication) deliverRequest(ctx context.Context, id common.MatchID, chatID common.ChatID, fallback *int64) error {
	match, err := p.Eve.Catalog.FindMatch(ctx, id)
	if err != nil || match == nil {
		return err
	}
	if match.Status != competition.MatchNotStarted || !match.ParticipantsKnown() || match.ScheduledAt == nil || !match.ScheduledAt.After(p.Eve.Clock.Now()) {
		return nil
	}

	settings, err := p.Eve.ChatSettings.Find(ctx, chatID)
	if err != nil || settings == nil || !settings.Active {
		return err
	}
	topic, err := publicationTopic(ctx, p.Eve.ChatSettings, *settings, match.EventID)
	if err != nil {
		return err
	}
	if topic == nil {
		topic = fallback
	}
	_, created, err := p.Predictions.Ensure(ctx, *match, chatID, topic)
	// Only the receipt reconciler can recover an uncertain send.
	if errors.Is(err, prediction.ErrPollUnconfirmed) {
		return &common.DiscardedError{Reason: "poll_unconfirmed"}
	}
	if created && p.Metrics != nil {
		p.Metrics.PredictionPolls.WithLabelValues("created").Inc()
	}
	return err
}
