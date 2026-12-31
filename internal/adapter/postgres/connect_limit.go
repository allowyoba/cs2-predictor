package postgres

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Pace new sessions only after a failed connection or primary check.
func ConfigurePrimaryRecovery(cfg *pgxpool.Config) {
	gate := new(recoveryGate)
	cfg.BeforeConnect = func(ctx context.Context, c *pgx.ConnConfig) error {
		wait, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		finish, err := gate.begin(wait)
		if err != nil {
			return err
		}
		c.Tracer = &connectionAttempt{QueryTracer: c.Tracer, finish: finish}
		return nil
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		err := RequirePrimary(ctx, c)
		c.Config().Tracer.(*connectionAttempt).finish(err)
		return err
	}
}

type recoveryGate struct {
	mu         sync.Mutex
	generation uint64
	delay      time.Duration
	next       time.Time
	probe      chan struct{}
}

func (g *recoveryGate) begin(ctx context.Context) (func(error), error) {
	for ctx.Err() == nil {
		g.mu.Lock()
		if g.delay == 0 {
			finish := g.completion(nil)
			g.mu.Unlock()
			return finish, nil
		}
		pending := g.probe
		if pending == nil {
			remaining := time.Until(g.next)
			if remaining <= 0 {
				g.probe = make(chan struct{})
				finish := g.completion(g.probe)
				g.mu.Unlock()
				return finish, nil
			}
			g.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-time.After(remaining):
			}
			continue
		}
		g.mu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
		}
	}
	return nil, ctx.Err()
}

func (g *recoveryGate) completion(probe chan struct{}) func(error) {
	generation := g.generation
	var once sync.Once
	return func(err error) {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			// Ignore the rest of the original burst while a probe owns recovery.
			if generation != g.generation {
				return
			}
			if probe != nil || err != nil {
				g.generation++
			}
			if probe != nil {
				g.probe = nil
				close(probe)
			}
			if err == nil {
				g.delay = 0
				return
			}
			g.delay = min(time.Second, max(100*time.Millisecond, g.delay*2))
			g.next = time.Now().Add(g.delay)
		})
	}
}

// Dial and authentication errors bypass pgxpool.AfterConnect.
type connectionAttempt struct {
	pgx.QueryTracer
	finish func(error)
}

func (a *connectionAttempt) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	return ctx
}
func (a *connectionAttempt) TraceConnectEnd(_ context.Context, data pgx.TraceConnectEndData) {
	if data.Err != nil {
		a.finish(data.Err)
	}
}
func (a *connectionAttempt) TraceQueryStart(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if a.QueryTracer != nil {
		return a.QueryTracer.TraceQueryStart(ctx, c, d)
	}
	return ctx
}
func (a *connectionAttempt) TraceQueryEnd(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryEndData) {
	if a.QueryTracer != nil {
		a.QueryTracer.TraceQueryEnd(ctx, c, d)
	}
}
