package telegram

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type eventQuery struct {
	user        int64
	group       common.ChatID
	game        competition.GameCode
	top         bool
	text, token string
	expires     time.Time
}

// Keep free text out of callback data. A restart expires outstanding searches.
type eventQueryCache struct {
	mu      sync.Mutex
	entries []eventQuery
}

func (c *eventQueryCache) save(q eventQuery, now time.Time) string {
	var id [12]byte
	rand.Read(id[:])
	q.token = "q-" + base64.RawURLEncoding.EncodeToString(id[:])
	q.expires = now.Add(15 * time.Minute)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= 256 {
		copy(c.entries, c.entries[1:])
		c.entries = c.entries[:255]
	}
	c.entries = append(c.entries, q)
	return q.token
}

func (c *eventQueryCache) lookup(token string, now time.Time) (eventQuery, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, q := range c.entries {
		if q.token == token && now.Before(q.expires) {
			return q, true
		}
	}
	return eventQuery{}, false
}
