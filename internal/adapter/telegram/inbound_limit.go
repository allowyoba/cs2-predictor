package telegram

import (
	"context"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// DefaultInboundPerSecond/DefaultInboundBurst bound how often a single
// Telegram user may trigger interactive commands — independent of
// rateLimiter, which paces this bot's own outbound Bot API calls.
// InboundLimiter instead protects the bot (and the database behind it) from
// one account mashing buttons or scripting a flood of commands: 2 actions
// per second with a burst of 4 comfortably covers fast manual use (rapid
// menu navigation, double-taps) while capping a sustained flood at a small,
// cheap-to-absorb rate.
const (
	DefaultInboundPerSecond = 2
	DefaultInboundBurst     = 4

	// inboundLimiterTTL bounds how long an idle user's limiter is kept —
	// without it a long-running process accumulates one limiter per
	// distinct user it has ever heard from.
	inboundLimiterTTL = 10 * time.Minute
)

// InboundLimiter throttles incoming updates per Telegram user id. Same
// "one token bucket per key, garbage-collected when idle" shape as
// rateLimiter (see ratelimit.go) — kept as a separate type because the two
// solve different problems (outbound pacing vs. inbound abuse) and are
// configured independently.
type InboundLimiter struct {
	rate  rate.Limit
	burst int

	mu     sync.Mutex
	perKey map[int64]*inboundLimiterEntry
	lastGC time.Time
	now    func() time.Time // overridable in tests
}

type inboundLimiterEntry struct {
	limiter  *rate.Limiter
	lastUsed time.Time
}

// NewInboundLimiter returns nil — meaning "no throttling" — when perSecond
// is zero or negative, so a handler built without one configured (every
// test today) behaves exactly as before.
func NewInboundLimiter(perSecond float64, burst int) *InboundLimiter {
	if perSecond <= 0 {
		return nil
	}
	return &InboundLimiter{rate: rate.Limit(perSecond), burst: burst, perKey: map[int64]*inboundLimiterEntry{}, now: time.Now}
}

// Allow reports whether userID may act right now, consuming one token from
// their bucket if so. A nil receiver always allows — the "disabled" case.
func (l *InboundLimiter) Allow(userID int64) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.gcLocked(now)

	entry, ok := l.perKey[userID]
	if !ok {
		entry = &inboundLimiterEntry{limiter: rate.NewLimiter(l.rate, l.burst)}
		l.perKey[userID] = entry
	}
	entry.lastUsed = now
	return entry.limiter.AllowN(now, 1)
}

// gcLocked drops limiters for users idle longer than the TTL. Swept at most
// once per TTL so the common path stays a single map lookup.
func (l *InboundLimiter) gcLocked(now time.Time) {
	if now.Sub(l.lastGC) < inboundLimiterTTL {
		return
	}
	l.lastGC = now
	for id, entry := range l.perKey {
		if now.Sub(entry.lastUsed) > inboundLimiterTTL {
			delete(l.perKey, id)
		}
	}
}

// updateActor identifies interaction updates eligible for silent throttling.
// Acknowledging a dropped poll answer would permanently lose the vote change.
func updateActor(update Update) (userID int64, ok bool) {
	switch {
	case update.Message != nil && update.Message.From != nil:
		return update.Message.From.ID, true
	case update.CallbackQuery != nil:
		return update.CallbackQuery.From.ID, true
	default:
		return 0, false
	}
}

type InteractionLimiter interface {
	Admit(ctx context.Context, botID, actorID int64) (bool, error)
}

func (l *InboundLimiter) Admit(_ context.Context, _ int64, actorID int64) (bool, error) {
	return l.Allow(actorID), nil
}

func (h *UpdateHandler) admitInteraction(ctx context.Context, u Update) (bool, error) {
	actor, ok := updateActor(u)
	if !ok || h.InboundLimiter == nil || u.PreCheckoutQuery != nil || (u.Message != nil && u.Message.SuccessfulPayment != nil) {
		return true, nil
	}
	return h.InboundLimiter.Admit(ctx, h.BotID, actor)
}
