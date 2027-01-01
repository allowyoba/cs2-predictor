package main

import (
	"context"
	"time"
)

// Spread non-urgent first runs across the shared database, including split roles.
var startupOffsets = map[string]time.Duration{
	"discover-events":   3 * time.Second,
	"prepare-digests":   8 * time.Second,
	"digests":           6 * time.Second,
	"webhook-watchdog":  9 * time.Second,
	"event-eve":         12 * time.Second,
	"market-previews":   16 * time.Second,
	"dead-letter-watch": 19 * time.Second,
	"annual-election":   24 * time.Second,
	"holiday-greetings": 29 * time.Second,
	"host-monitor":      34 * time.Second,
	"player-activity":   41 * time.Second,
}

func startupDelay(name string, interval, initial time.Duration) time.Duration {
	if initial != 0 || interval <= 0 {
		return initial
	}
	return min(interval/2, startupOffsets[name])
}

func waitForRankingCache(ctx context.Context, index int) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After((52 + time.Duration(index)*30) * time.Second):
		return ctx.Err() == nil
	}
}

// Leave a connection for result acknowledgements even at the minimum worker pool size.
type reportSlot chan struct{}

func (s reportSlot) wrap(role runtimeRole, fn func(context.Context)) func(context.Context) {
	if role != roleWorker {
		return fn
	}
	return func(ctx context.Context) {
		select {
		case <-ctx.Done():
			return
		case s <- struct{}{}:
			defer func() { <-s }()
			if ctx.Err() == nil {
				fn(ctx)
			}
		}
	}
}
