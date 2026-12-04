package app

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunFixedDelay_SkipsJobWhenAlreadyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	RunFixedDelay(ctx, time.Hour, 0, func(context.Context) {
		t.Error("job ran after scheduler was canceled")
	})
}

func TestRunFixedDelay_RunsImmediatelyThenRespectsDelay(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var runs atomic.Int32

	done := make(chan struct{})
	go func() {
		RunFixedDelay(ctx, 20*time.Millisecond, 0, func(context.Context) {
			runs.Add(1)
		})
		close(done)
	}()

	// The first run should happen immediately, well before one delay period.
	time.Sleep(5 * time.Millisecond)
	if got := runs.Load(); got != 1 {
		t.Fatalf("runs after 5ms = %d, want 1 (immediate first run)", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RunFixedDelay did not return after context cancellation")
	}
}

func TestRunFixedDelay_StopsOnContextCancelDuringDelay(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var runs atomic.Int32

	done := make(chan struct{})
	go func() {
		RunFixedDelay(ctx, time.Hour, 0, func(context.Context) {
			runs.Add(1)
		})
		close(done)
	}()

	time.Sleep(5 * time.Millisecond) // let the immediate first run happen
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RunFixedDelay did not stop promptly on cancellation")
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("runs = %d, want exactly 1 (cancelled during the long delay, before a second run)", got)
	}
}

func TestRunFixedDelay_InitialDelayOnlyAppliesToFirstRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		start := time.Now()
		runs := make(chan time.Duration)
		go RunFixedDelay(ctx, time.Minute, 20*time.Second, func(context.Context) {
			runs <- time.Since(start)
		})
		if first, second := <-runs, <-runs; first != 20*time.Second || second != 80*time.Second {
			t.Fatalf("run times = %v, %v; want 20s, 80s", first, second)
		}
	})
}

func TestRunFixedDelay_CancelsBeforeDelayedJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			RunFixedDelay(ctx, time.Minute, time.Minute, func(context.Context) {
				t.Error("job ran despite cancellation during its initial delay")
			})
		}()
		synctest.Wait()
		cancel()
		<-done
	})
}
