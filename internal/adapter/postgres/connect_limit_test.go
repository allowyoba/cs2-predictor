package postgres

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestRecoveryGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gate recoveryGate
		begin := func() func(error) {
			fn, err := gate.begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return fn
		}
		failure := errors.New("offline")
		first, stale := begin(), begin()
		first(failure)
		for _, delay := range []time.Duration{100, 200, 400, 800, 1000, 1000} {
			start := time.Now()
			finish := begin()
			if time.Since(start) != delay*time.Millisecond {
				t.Fatal("unexpected retry interval")
			}
			finish(failure)
		}
		active := begin()
		done := make(chan func(error), 8)
		for range 8 {
			go func() {
				fn, _ := gate.begin(t.Context())
				done <- fn
			}()
		}
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := gate.begin(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("wait did not expire")
		}
		if len(done) != 0 {
			t.Fatal("parallel probes admitted")
		}
		active(nil)
		synctest.Wait()
		if len(done) != 8 {
			t.Fatal("healthy pool still limited")
		}
		for range 8 {
			(<-done)(nil)
		}
		stale(failure)
		start := time.Now()
		begin()(nil)
		if time.Since(start) != 0 {
			t.Fatal("stale failure restarted backoff")
		}
	})
}
