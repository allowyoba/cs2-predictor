package app

import (
	"context"
	"time"
)

// RunFixedDelay waits for the initial delay, then waits between completed runs.
// A zero initial delay starts the first run immediately.
func RunFixedDelay(ctx context.Context, delay, initialDelay time.Duration, job func(ctx context.Context)) {
	if initialDelay > 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(initialDelay):
		}
	}
	for ctx.Err() == nil {
		job(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
