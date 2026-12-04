package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"cs2predictor/internal/platform/common"
)

type fakeClusterLock struct{}

func (fakeClusterLock) Execute(ctx context.Context, name string, action func(ctx context.Context) error) (bool, error) {
	return true, action(ctx)
}

type fakeOutbox struct {
	pending   []common.OutboxMessage
	published []uuid.UUID
	failed    map[uuid.UUID]string
	// deferred records what was held and until when — the distinction
	// between "not now" and "failed" is the whole point of Defer.
	deferred map[uuid.UUID]time.Time
}

func newFakeOutbox(messages ...common.OutboxMessage) *fakeOutbox {
	return &fakeOutbox{pending: messages, failed: map[uuid.UUID]string{}}
}
func (o *fakeOutbox) Enqueue(context.Context, string, string, string, string) (uuid.UUID, error) {
	return uuid.New(), nil
}
func (o *fakeOutbox) Defer(ctx context.Context, id uuid.UUID, _ time.Time, until time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.deferred == nil {
		o.deferred = map[uuid.UUID]time.Time{}
	}
	o.deferred[id] = until
	return nil
}
func (o *fakeOutbox) Pending(context.Context, int) ([]common.OutboxMessage, error) {
	return o.pending, nil
}
func (o *fakeOutbox) Published(ctx context.Context, id uuid.UUID, _ time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	o.published = append(o.published, id)
	return nil
}
func (o *fakeOutbox) Failed(_ context.Context, id uuid.UUID, _ time.Time, errText string) error {
	o.failed[id] = errText
	return nil
}

type fakePublisher struct {
	eventType string
	err       error
	published int
	afterSend func()
}

func (p *fakePublisher) Supports(eventType string) bool { return eventType == p.eventType }
func (p *fakePublisher) Publish(context.Context, common.OutboxMessage) error {
	p.published++
	if p.afterSend != nil {
		p.afterSend()
	}
	return p.err
}

func newTestMetrics() *Metrics { return NewMetrics(prometheus.NewRegistry()) }

func TestOutboxDispatcher_PublishesSupportedMessage(t *testing.T) {
	msg := common.OutboxMessage{ID: uuid.New(), Type: "telegram.match-result", Payload: "{}", OccurredAt: time.Now()}
	outbox := newFakeOutbox(msg)
	publisher := &fakePublisher{eventType: "telegram.match-result"}
	d := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{publisher}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default()}

	d.Dispatch(context.Background())

	if publisher.published != 1 {
		t.Fatalf("publisher.published = %d, want 1", publisher.published)
	}
	if len(outbox.published) != 1 || outbox.published[0] != msg.ID {
		t.Fatalf("expected message %v marked published, got %v", msg.ID, outbox.published)
	}
	if len(outbox.failed) != 0 {
		t.Fatalf("expected no failures, got %v", outbox.failed)
	}
}

func TestOutboxDispatcher_AcknowledgesSuccessfulSendDuringShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	msg := common.OutboxMessage{ID: uuid.New(), Type: "telegram.match-result", Payload: "{}", OccurredAt: time.Now()}
	outbox := newFakeOutbox(msg)
	publisher := &fakePublisher{eventType: msg.Type, afterSend: cancel}
	d := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{publisher}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default()}

	d.Dispatch(ctx)

	if len(outbox.published) != 1 || outbox.published[0] != msg.ID {
		t.Fatalf("successful send was not acknowledged: %v", outbox.published)
	}
}

func TestOutboxDispatcher_MarksFailedWhenNoPublisherSupportsType(t *testing.T) {
	msg := common.OutboxMessage{ID: uuid.New(), Type: "unknown.type", Payload: "{}", OccurredAt: time.Now()}
	outbox := newFakeOutbox(msg)
	publisher := &fakePublisher{eventType: "telegram.match-result"}
	d := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{publisher}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default()}

	d.Dispatch(context.Background())

	if publisher.published != 0 {
		t.Fatalf("expected the mismatched publisher not to be called, got %d calls", publisher.published)
	}
	if _, failed := outbox.failed[msg.ID]; !failed {
		t.Fatal("expected the message to be marked failed")
	}
}

func TestOutboxDispatcher_MarksFailedWhenPublisherErrors(t *testing.T) {
	msg := common.OutboxMessage{ID: uuid.New(), Type: "telegram.match-result", Payload: "{}", OccurredAt: time.Now()}
	outbox := newFakeOutbox(msg)
	publisher := &fakePublisher{eventType: "telegram.match-result", err: errors.New("telegram is down")}
	d := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{publisher}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default()}

	d.Dispatch(context.Background())

	if len(outbox.published) != 0 {
		t.Fatalf("expected no messages marked published, got %v", outbox.published)
	}
	if outbox.failed[msg.ID] != "telegram is down" {
		t.Fatalf("failed reason = %q, want %q", outbox.failed[msg.ID], "telegram is down")
	}
}

// A message that fails on what Pending's attempts<OutboxMaxAttempts cutoff
// makes its LAST allowed attempt goes permanently quiet afterward — Pending
// will never return it again. That transition must be its own observable
// signal (a dedicated metric label), not indistinguishable from every
// ordinary retryable failure, or an operator has no way to notice a message
// silently gave up forever.
func TestOutboxDispatcher_RecordsExhaustedMetricOnTheFinalAttempt(t *testing.T) {
	msg := common.OutboxMessage{
		ID: uuid.New(), Type: "telegram.match-result", Payload: "{}", OccurredAt: time.Now(),
		Attempts: common.OutboxMaxAttempts - 1, // this failure will push it to the cap
	}
	for _, tc := range []struct {
		name       string
		publishers []common.OutboxPublisher
	}{
		{name: "publisher error", publishers: []common.OutboxPublisher{&fakePublisher{eventType: msg.Type, err: errors.New("telegram is down")}}},
		{name: "missing publisher"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outbox := newFakeOutbox(msg)
			metrics := newTestMetrics()
			d := &OutboxDispatcher{Outbox: outbox, Publishers: tc.publishers, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: metrics, Log: slog.Default()}

			d.Dispatch(context.Background())

			if got := testutil.ToFloat64(metrics.OutboxEvents.WithLabelValues("exhausted", msg.Type)); got != 1 {
				t.Fatalf("exhausted metric = %v, want 1", got)
			}
		})
	}
}

// A message with attempts still comfortably under the cap must NOT trip the
// exhausted signal — only the attempt that crosses the cap should.
func TestOutboxDispatcher_DoesNotRecordExhaustedBeforeTheFinalAttempt(t *testing.T) {
	msg := common.OutboxMessage{
		ID: uuid.New(), Type: "telegram.match-result", Payload: "{}", OccurredAt: time.Now(),
		Attempts: 1,
	}
	outbox := newFakeOutbox(msg)
	publisher := &fakePublisher{eventType: "telegram.match-result", err: errors.New("telegram is down")}
	metrics := newTestMetrics()
	d := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{publisher}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: metrics, Log: slog.Default()}

	d.Dispatch(context.Background())

	if got := testutil.ToFloat64(metrics.OutboxEvents.WithLabelValues("exhausted", msg.Type)); got != 0 {
		t.Fatalf("exhausted metric = %v, want 0 (not yet at the retry cap)", got)
	}
}

// "Not now" and "failed" must stay different things. A chat's quiet hours
// can easily be nine hours long; counting each check as a failed attempt
// would exhaust the retry budget overnight and lose the message for good.
func TestDispatch_HeldMessageIsRescheduledWithoutSpendingAnAttempt(t *testing.T) {
	message := common.OutboxMessage{ID: uuid.New(), Type: "telegram.big-event-discovered", OccurredAt: time.Now()}
	outbox := newFakeOutbox(message)
	until := time.Now().Add(6 * time.Hour)
	dispatcher := &OutboxDispatcher{
		Outbox: outbox,
		Publishers: []common.OutboxPublisher{&fakePublisher{
			eventType: "telegram.big-event-discovered",
			err:       common.Deferred(until, "quiet hours"),
		}},
		Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default(),
	}

	dispatcher.Dispatch(context.Background())

	if len(outbox.failed) != 0 {
		t.Fatalf("a held message must not be marked failed, got %v", outbox.failed)
	}
	if len(outbox.published) != 0 {
		t.Fatal("a held message was not published")
	}
	got, ok := outbox.deferred[message.ID]
	if !ok {
		t.Fatalf("expected the message to be deferred, got %v", outbox.deferred)
	}
	if !got.Equal(until) {
		t.Fatalf("deferred until %s, want %s", got, until)
	}
}

func TestDispatch_RecipientHoldSkipsLaterMessagesInBatch(t *testing.T) {
	first := common.OutboxMessage{ID: uuid.New(), Type: "telegram.event-eve", Payload: `{"chatId":42}`}
	second := first
	second.ID = uuid.New()
	outbox := newFakeOutbox(first, second)
	until := time.Now().Add(time.Minute)
	publisher := &fakePublisher{
		eventType: first.Type,
		err:       &common.DeferredError{Until: until, Reason: "rate limit", HoldRecipient: true},
	}
	dispatcher := &OutboxDispatcher{
		Outbox: outbox, Publishers: []common.OutboxPublisher{publisher},
		Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default(),
	}
	dispatcher.Dispatch(context.Background())
	if publisher.published != 1 || len(outbox.failed) != 0 {
		t.Fatalf("want one send and no failures, got %d sends and %v failures", publisher.published, outbox.failed)
	}
	for _, message := range []common.OutboxMessage{first, second} {
		if got := outbox.deferred[message.ID]; !got.Equal(until) {
			t.Fatalf("message %s deferred until %v, want %v", message.ID, got, until)
		}
	}
}

type holdingTestOutbox struct {
	*fakeOutbox
	holds map[int64]time.Time
}

func (o *holdingTestOutbox) HoldRecipient(ctx context.Context, destination int64, until time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	o.holds[destination] = until
	return nil
}

func TestDispatch_PersistsRecipientHoldDuringShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	msg := common.OutboxMessage{ID: uuid.New(), Type: "telegram.event-eve", Payload: `{"chatId":42}`}
	outbox := &holdingTestOutbox{fakeOutbox: newFakeOutbox(msg), holds: map[int64]time.Time{}}
	until := time.Now().Add(time.Minute)
	publisher := &fakePublisher{
		eventType: msg.Type,
		err:       &common.DeferredError{Until: until, HoldRecipient: true},
		afterSend: cancel,
	}
	d := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{publisher}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default()}

	d.Dispatch(ctx)

	if !outbox.holds[42].Equal(until) || !outbox.deferred[msg.ID].Equal(until) || len(outbox.failed) != 0 {
		t.Fatalf("hold=%v, deferral=%v, failures=%v", outbox.holds, outbox.deferred, outbox.failed)
	}
}

func TestDispatch_CanceledSendPreservesRetryBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	msg := common.OutboxMessage{ID: uuid.New(), Type: "telegram.event-eve"}
	outbox := newFakeOutbox(msg)
	publisher := &fakePublisher{eventType: msg.Type, err: context.Canceled, afterSend: cancel}
	d := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{publisher}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default()}

	d.Dispatch(ctx)

	if publisher.published != 1 || len(outbox.failed) != 0 {
		t.Fatalf("sends=%d, failures=%v", publisher.published, outbox.failed)
	}
}

type discardableTestOutbox struct {
	*fakeOutbox
	discarded []uuid.UUID
}

func (o *discardableTestOutbox) Discard(_ context.Context, id uuid.UUID, _ time.Time, _ string) error {
	o.discarded = append(o.discarded, id)
	return nil
}
func TestOutboxDispatcherDiscardsUnavailableDestinationWithoutReportingDelivery(t *testing.T) {
	msg := common.OutboxMessage{ID: uuid.New(), Type: "telegram.match-result", OccurredAt: time.Now()}
	outbox := &discardableTestOutbox{fakeOutbox: newFakeOutbox(msg)}
	publisher := &fakePublisher{eventType: msg.Type, err: &common.DiscardedError{Reason: "group deleted"}}
	dispatcher := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{publisher}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default()}
	dispatcher.Dispatch(context.Background())
	if len(outbox.discarded) != 1 || len(outbox.failed) != 0 || len(outbox.published) != 0 {
		t.Fatalf("wrong terminal state: %+v", outbox)
	}
}

type groupedOutbox struct {
	common.Outbox
	messages []common.OutboxMessage
}

func (o *groupedOutbox) Pending(context.Context, int) ([]common.OutboxMessage, error) {
	return o.messages, nil
}
func (o *groupedOutbox) Published(context.Context, uuid.UUID, time.Time) error      { return nil }
func (o *groupedOutbox) Failed(context.Context, uuid.UUID, time.Time, string) error { return nil }

type groupedPublisher struct {
	fast  chan struct{}
	order []int
	mu    sync.Mutex
}

func (p *groupedPublisher) Supports(string) bool { return true }
func (p *groupedPublisher) Publish(ctx context.Context, m common.OutboxMessage) error {
	var payload struct {
		ChatID   int `json:"chatId"`
		UserID   int `json:"userId"`
		Sequence int `json:"sequence"`
	}
	if err := json.Unmarshal([]byte(m.Payload), &payload); err != nil {
		return err
	}
	if payload.ChatID == 2 || (payload.ChatID == 0 && payload.UserID == 2) {
		close(p.fast)
		return nil
	}
	select {
	case <-p.fast:
	case <-ctx.Done():
		return ctx.Err()
	}
	p.mu.Lock()
	p.order = append(p.order, payload.Sequence)
	p.mu.Unlock()
	return nil
}
func TestOutboxKeepsRecipientOrderWithoutBlockingOtherRecipients(t *testing.T) {
	for name, payloads := range map[string][]string{
		"chats": {
			`{"chatId":1,"sequence":1}`, `{"chatId":1,"sequence":2}`, `{"chatId":2,"sequence":1}`,
		},
		"personal notifications": {
			`{"userId":1,"sequence":1}`, `{"userId":1,"sequence":2}`, `{"userId":2,"sequence":1}`,
		},
		"shared destination across formats": {
			`{"userId":1,"sequence":1}`, `{"chatId":1,"userId":2,"sequence":2}`, `{"userId":2,"sequence":1}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			p := &groupedPublisher{fast: make(chan struct{})}
			outbox := &groupedOutbox{}
			for _, payload := range payloads {
				outbox.messages = append(outbox.messages, common.OutboxMessage{ID: uuid.New(), Payload: payload})
			}
			d := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{p}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default()}
			d.Dispatch(ctx)
			if len(p.order) != 2 || p.order[0] != 1 || p.order[1] != 2 {
				t.Fatalf("recipient ordering lost or blocked: %v", p.order)
			}
		})
	}
}

func TestDeliveryDestinationNormalizesLegacyIDs(t *testing.T) {
	for payload, want := range map[string]int64{
		`{"chat_id":"-100123","userId":5}`: -100123,
		`{"chatId":0,"user_id":"7"}`:       7,
		`{"chatId":null,"userId":9}`:       9,
		`{"chatId":"invalid"}`:             0,
	} {
		if got := deliveryDestination(payload); got != want {
			t.Errorf("%s: destination=%d, want %d", payload, got, want)
		}
	}
}

type supersededRecapOutbox struct{ *fakeOutbox }

func (o *supersededRecapOutbox) ResultDeliveryPending(context.Context, uuid.UUID, time.Time) (bool, error) {
	return false, nil
}

func TestOutboxDispatcherSkipsRecapSupersededAfterQueueRead(t *testing.T) {
	msg := common.OutboxMessage{ID: uuid.New(), Type: "telegram.event-finished", Payload: "{}", OccurredAt: time.Now()}
	outbox := &supersededRecapOutbox{fakeOutbox: newFakeOutbox(msg)}
	publisher := &fakePublisher{eventType: msg.Type}
	dispatcher := &OutboxDispatcher{Outbox: outbox, Publishers: []common.OutboxPublisher{publisher}, Lock: fakeClusterLock{}, BatchSize: 10, Metrics: newTestMetrics(), Log: slog.Default()}

	dispatcher.Dispatch(context.Background())

	if publisher.published != 0 || len(outbox.published) != 0 || len(outbox.failed) != 0 {
		t.Fatalf("superseded recap reached delivery: published=%d, outbox=%+v", publisher.published, outbox)
	}
}
