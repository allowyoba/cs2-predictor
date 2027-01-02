package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"cybersport-predictor/internal/app"
)

func TestStartupPriorities(t *testing.T) {
	for _, name := range []string{"database-state", "check-poll-deadlines", "apply-poll-deadlines", "close-due-polls", "outbox", "recover-poll-votes", "recover-odds-votes", "synchronize-matches", "apply-match-snapshots", "event-reactions", "retry-match-settlements", "odds-lifecycle", "ai-predictions", "poll-reminders"} {
		if startupDelay(name, time.Minute, 0) != 0 {
			t.Errorf("urgent job delayed: %s", name)
		}
	}
	seen := map[time.Duration]string{}
	for name, offset := range startupOffsets {
		owner := roleAll
		if name == "prepare-digests" {
			owner = roleWorker
		}
		if !owner.runs(name) || offset <= 0 || offset >= time.Minute || seen[offset] != "" {
			t.Fatalf("invalid startup slot for %s", name)
		}
		seen[offset] = name
		if startupDelay(name, 2*time.Second, 0) != time.Second || startupDelay(name, time.Minute, 7*time.Second) != 7*time.Second {
			t.Errorf("interval or explicit delay ignored for %s", name)
		}
	}
}

func TestStartupSpacingAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		runs := make(chan time.Duration, 3)
		for _, name := range []string{"close-due-polls", "digests", "player-activity"} {
			go app.RunFixedDelay(ctx, time.Minute, startupDelay(name, time.Minute, 0), func(context.Context) { runs <- time.Since(start) })
		}
		synctest.Wait()
		if len(runs) != 1 || <-runs != 0 {
			t.Fatal("only closure should run immediately")
		}
		time.Sleep(6 * time.Second)
		synctest.Wait()
		if len(runs) != 1 || <-runs != 6*time.Second {
			t.Fatal("digest not released at its offset")
		}
		cancel()
		synctest.Wait()
		time.Sleep(time.Minute)
		if len(runs) != 0 {
			t.Fatal("job started during shutdown")
		}
	})
}

func TestRankingCacheStartupCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan bool, 2)
		for i := range 2 {
			go func() { done <- waitForRankingCache(ctx, i) }()
		}
		synctest.Wait()
		time.Sleep(52 * time.Second)
		synctest.Wait()
		if len(done) != 1 || !<-done {
			t.Fatal("expected only first cache task")
		}
		cancel()
		synctest.Wait()
		if len(done) != 1 || <-done {
			t.Fatal("second cache task survived shutdown")
		}
	})
}

func TestReportSlotCancellationAndCompact(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slot := make(reportSlot, 1)
		slot <- struct{}{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ran := make(chan bool, 3)
		job := func(context.Context) { ran <- true }
		go slot.wrap(roleWorker, job)(ctx)
		synctest.Wait()
		if len(ran) != 0 {
			t.Fatal("worker exceeded report budget")
		}
		slot.wrap(roleAll, job)(ctx)
		cancel()
		synctest.Wait()
		if len(ran) != 1 {
			t.Fatal("compact delayed or canceled worker ran")
		}
		<-slot
		slot.wrap(roleWorker, job)(t.Context())
		if len(ran) != 2 || len(slot) != 0 {
			t.Fatal("report capacity not restored")
		}
	})
}
