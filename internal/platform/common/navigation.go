package common

import (
	"context"
	"sync/atomic"
)

// A successful API response can still be an access notice or an expired button.
type Navigation struct {
	outcome atomic.Uint32
}

type navigationKey struct{}

const (
	denied uint32 = iota + 1
	invalid
)

func ObserveNavigation(ctx context.Context) (context.Context, *Navigation) {
	n := &Navigation{}
	return context.WithValue(ctx, navigationKey{}, n), n
}

func DenyNavigation(ctx context.Context) {
	if n, ok := ctx.Value(navigationKey{}).(*Navigation); ok {
		n.outcome.Store(denied)
	}
}

func InvalidateNavigation(ctx context.Context) {
	if n, ok := ctx.Value(navigationKey{}).(*Navigation); ok {
		n.outcome.CompareAndSwap(0, invalid)
	}
}

func (n *Navigation) Result() string {
	if n != nil {
		switch n.outcome.Load() {
		case denied:
			return "denied"
		case invalid:
			return "invalid"
		}
	}
	return "ok"
}
