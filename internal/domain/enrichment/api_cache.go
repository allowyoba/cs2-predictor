package enrichment

import (
	"context"
	"time"
)

// ReserveRequest counts attempts before I/O, including timeouts and failures.
type APICache interface {
	CachedResponse(context.Context, string, time.Time) ([]byte, error)
	CacheResponse(context.Context, string, []byte, time.Time) error
	ReserveRequest(context.Context, string, time.Time, int, int) (bool, error)
}
