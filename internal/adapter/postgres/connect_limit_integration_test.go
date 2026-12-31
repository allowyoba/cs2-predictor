//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPrimaryRecoveryKeepsHealthyConcurrency(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(sharedDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 8
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	trace := new(voteTrace)
	cfg.ConnConfig.Tracer = trace
	dial := cfg.ConnConfig.DialFunc
	var running, peak atomic.Int32
	var offline atomic.Bool
	resume := make(chan struct{})
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for old := peak.Load(); n > old; old = peak.Load() {
			if peak.CompareAndSwap(old, n) {
				break
			}
		}
		select {
		case <-resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if offline.Load() {
			return nil, errors.New("offline")
		}
		return dial(ctx, network, addr)
	}
	pg.ConfigurePrimaryRecovery(cfg)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	type result struct {
		conn *pgxpool.Conn
		err  error
	}
	acquired := make(chan result, 8)
	for range 8 {
		go func() { c, e := pool.Acquire(ctx); acquired <- result{c, e} }()
	}
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) && (pool.Stat().ConstructingConns() < 8 || running.Load() < 8) {
		time.Sleep(time.Millisecond)
	}
	blocked := pool.Stat().ConstructingConns()
	close(resume)
	var held []*pgxpool.Conn
	defer func() {
		for _, c := range held {
			c.Release()
		}
	}()
	for range 8 {
		r := <-acquired
		if r.err != nil {
			t.Error("could not drain handshake queue", r.err)
			continue
		}
		held = append(held, r.conn)
	}
	if blocked != 8 || peak.Load() != 8 || len(held) != 8 || trace.queries.Load() < 8 {
		t.Fatalf("constructing=%d peak=%d checked out=%d probes=%d", blocked, peak.Load(), len(held), trace.queries.Load())
	}
	for _, c := range held {
		c.Release()
	}
	held = nil
	pool.Reset()
	offline.Store(true)
	for range 4 {
		if err := pool.Ping(ctx); err == nil {
			t.Fatal("connected during outage")
		}
	}
	offline.Store(false)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal("failed to recover after dial errors", err)
	}
}

func TestPrimaryGateReleasesRejectedSession(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(sharedDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	pg.ConfigurePrimaryRecovery(cfg)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	replica, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()
	if err := replica.Ping(ctx); err == nil {
		t.Fatal("accepted read-only session")
	}
	writable := cfg.Copy()
	delete(writable.ConnConfig.RuntimeParams, "default_transaction_read_only")
	primary, err := pgxpool.NewWithConfig(ctx, writable)
	if err != nil {
		t.Fatal(err)
	}
	defer primary.Close()
	if err := primary.Ping(ctx); err != nil {
		t.Fatal("rejected session leaked slot", err)
	}
}
