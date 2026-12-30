package telegram

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"cybersport-predictor/internal/platform/common"
)

// Pace requests against all three budgets: roughly 30 messages/sec overall, 1/sec per
// chat and 20/min per group. The minute budget matters even when each second stays
// within its limit.
//
// Apply the per-chat budgets to DMs too. Call still handles 429 responses when pacing
// isn't enough.
const (
	DefaultGlobalMessagesPerSecond  = 25 // a little under 30, deliberately
	DefaultPerChatMessagesPerSecond = 1
	// perChatMessagesPerMinute mirrors Telegram's documented per-group
	// ceiling exactly, so it isn't a tunable like the two rates above.
	perChatMessagesPerMinute = 20

	globalBurst           = 5
	perChatBurst          = 1
	perChatPerMinuteBurst = perChatMessagesPerMinute

	// perChatLimiterTTL bounds how long an idle chat's limiter is kept.
	// Without it a long-running process accumulates one limiter per chat it
	// has ever messaged.
	perChatLimiterTTL = 30 * time.Minute
)

// rateLimiter paces outbound Bot API calls: one global bucket plus two per
// destination chat (per-second and per-minute — see the doc comment
// above). Waiting happens before the request is sent, so a burst is spread
// out rather than rejected and retried.
type rateLimiter struct {
	global      *rate.Limiter
	perChatRate rate.Limit

	mu      sync.Mutex
	perChat map[int64]*chatLimiter
	lastGC  time.Time
	now     func() time.Time // overridable in tests
}

type chatLimiter struct {
	perSecond *rate.Limiter
	perMinute *rate.Limiter
	lastUsed  time.Time
	cooldown  time.Time
}

// newRateLimiter returns nil — meaning "no pacing" — when either rate is
// zero or negative. That is the default for a Client built without limits
// configured, which keeps tests running at full speed; production sets real
// values (see Config.GlobalMessagesPerSecond).
func newRateLimiter(globalPerSecond, perChatPerSecond float64) *rateLimiter {
	if globalPerSecond <= 0 || perChatPerSecond <= 0 {
		return nil
	}
	return &rateLimiter{
		global:      rate.NewLimiter(rate.Limit(globalPerSecond), globalBurst),
		perChatRate: rate.Limit(perChatPerSecond),
		perChat:     map[int64]*chatLimiter{},
		now:         time.Now,
	}
}

// wait blocks until this call may go out, or until ctx is done. chatID 0
// means "no particular chat" (getMe, answerCallbackQuery and friends): those
// still count against the global budget but need no per-chat pacing.
func (l *rateLimiter) wait(ctx context.Context, chatID int64) error {
	if l == nil {
		return nil
	}
	if err := l.global.Wait(ctx); err != nil {
		return err
	}
	if chatID == 0 {
		return nil
	}
	entry := l.forChat(chatID)
	if err := entry.perSecond.Wait(ctx); err != nil {
		return err
	}
	return entry.perMinute.Wait(ctx)
}

func (l *rateLimiter) forChat(chatID int64) *chatLimiter {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.gcLocked(now)

	return l.forChatLocked(chatID, now)
}

func (l *rateLimiter) forChatLocked(chatID int64, now time.Time) *chatLimiter {
	entry, ok := l.perChat[chatID]
	if !ok {
		entry = &chatLimiter{
			perSecond: rate.NewLimiter(l.perChatRate, perChatBurst),
			perMinute: rate.NewLimiter(rate.Limit(perChatMessagesPerMinute)/60, perChatPerMinuteBurst),
		}
		l.perChat[chatID] = entry
	}
	entry.lastUsed = now
	return entry
}

// gcLocked drops limiters for chats that have been idle longer than the
// TTL. Swept at most once per TTL so the common path stays a map lookup.
func (l *rateLimiter) gcLocked(now time.Time) {
	if now.Sub(l.lastGC) < perChatLimiterTTL {
		return
	}
	l.lastGC = now
	for id, entry := range l.perChat {
		if now.Sub(entry.lastUsed) > perChatLimiterTTL && !entry.cooldown.After(now) {
			delete(l.perChat, id)
		}
	}
}

// Membership lookups share the global budget but send no message to the chat.
func messageDestination(method string, payload any) int64 {
	switch method {
	case "getChatMember", "getChatAdministrators":
		return 0
	default:
		return chatIDFromPayload(payload)
	}
}

// chatIDFromPayload digs the destination chat out of a Bot API payload, so
// pacing works without every call site having to declare it. Telegram's own
// field is always named chat_id, and is either the numeric id or a
// "@channelusername" string (which has no numeric id to pace by).
func chatIDFromPayload(payload any) int64 {
	m, ok := payload.(map[string]any)
	if !ok {
		return 0
	}
	switch v := m["chat_id"].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	default:
		return 0
	}
}

// SharedPacing coordinates split processes without holding a connection while waiting.
type SharedPacing interface {
	Reserve(context.Context, int64, time.Duration, time.Duration, int) (time.Duration, error)
	Cooldown(context.Context, int64, time.Duration) error
}

func (l *rateLimiter) hold(dest int64, delay time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.gcLocked(now)
	entry := l.forChatLocked(dest, now)
	if until := now.Add(delay); until.After(entry.cooldown) {
		entry.cooldown = until
	}
}

func (l *rateLimiter) remaining(dest int64) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	var remaining time.Duration
	for _, id := range []int64{0, dest} {
		if entry := l.perChat[id]; entry != nil {
			remaining = max(remaining, entry.cooldown.Sub(now))
		}
	}
	return remaining
}

func pacingError(ctx context.Context, dest int64, delay time.Duration) error {
	if common.IsQueuedDelivery(ctx) {
		return &common.DeferredError{Until: time.Now().Add(delay), Reason: "Telegram rate limit", HoldRecipient: dest != 0}
	}
	return &APIError{Method: "pacing", Message: "telegram cooldown active", ErrorCode: 429, RetryAfter: int((delay-1)/time.Second) + 1}
}

func (c *Client) pace(ctx context.Context, dest int64) error {
	gate := c.config.SharedPacing
	if gate == nil {
		if c.limiter == nil {
			return nil
		}
		if delay := c.limiter.remaining(dest); delay > 0 {
			return pacingError(ctx, dest, delay)
		}
		if err := c.limiter.wait(ctx, dest); err != nil {
			return err
		}
		if delay := c.limiter.remaining(dest); delay > 0 {
			return pacingError(ctx, dest, delay)
		}
		return nil
	}
	until := time.Now().Add(maxRetryWait)
	for {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		delay, err := gate.Reserve(probe, dest, time.Second/DefaultGlobalMessagesPerSecond, time.Second/DefaultPerChatMessagesPerSecond, perChatMessagesPerMinute)
		cancel()
		if err != nil {
			return errors.New("telegram pacing unavailable")
		}
		if delay <= 0 {
			return nil
		}
		if time.Now().Add(delay).After(until) {
			return pacingError(ctx, dest, delay)
		}
		if err := sleepContext(ctx, delay); err != nil {
			return err
		}
	}
}

func (c *Client) throttle(ctx context.Context, dest int64, e *APIError) {
	if !e.IsRateLimited() {
		return
	}
	if c.config.SharedPacing == nil {
		if c.limiter != nil {
			c.limiter.hold(dest, e.retryAfterDuration())
		}
		return
	}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := c.config.SharedPacing.Cooldown(save, dest, e.retryAfterDuration()); err != nil {
		slog.Warn("Telegram cooldown persistence failed")
	}
}
