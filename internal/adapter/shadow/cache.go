package shadow

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/platform/quota"
)

type catalogStore interface {
	CachedResponse(context.Context, string, time.Time) ([]byte, error)
	ClaimCatalog(context.Context, string, []byte) (bool, error)
	PublishCatalog(context.Context, string, []byte, []byte, time.Time) (bool, error)
}

type snapshot struct {
	Observed time.Time
	Rows     []Fixture
}

// Fixtures shares one normalized response across instances. No raw provider data or credentials are cached.
func (c Catalog) Fixtures(ctx context.Context, game string, account quota.Allowance) ([]Fixture, error) {
	result, err := c.snapshot(ctx, game, account)
	return result.Rows, err
}

func (c Catalog) snapshot(ctx context.Context, game string, account quota.Allowance) (snapshot, error) {
	if strings.TrimSpace(c.Key) == "" {
		return snapshot{}, ErrDeferred
	}
	if game != "cs2" && game != "dota2" {
		return snapshot{}, ErrInvalid
	}
	store, ok := c.Client.Budget.(catalogStore)
	if !ok {
		rows, err := c.load(ctx, game, account)
		return snapshot{Observed: time.Now().UTC(), Rows: rows}, err
	}
	key := "shadow:v1:" + c.Source
	if c.Source == "ODDSLINK" {
		key = "shadow:v2:ODDSLINK:" + game
	}
	token := []byte("lease:" + uuid.NewString())
	wait := 100 * time.Millisecond
	for {
		b, err := store.CachedResponse(ctx, key, time.Now())
		if err != nil {
			return snapshot{}, err
		}
		if len(b) > 0 && !bytes.HasPrefix(b, []byte("lease:")) {
			return readCatalog(b, time.Now())
		}
		if len(b) == 0 {
			claimed, err := store.ClaimCatalog(ctx, key, token)
			if err != nil {
				return snapshot{}, err
			}
			if claimed {
				return c.refresh(ctx, store, key, token, game, account)
			}
		}
		select {
		case <-ctx.Done():
			return snapshot{}, ctx.Err()
		case <-time.After(wait):
			wait = min(wait*2, time.Second)
		}
	}
}

func (c Catalog) refresh(ctx context.Context, store catalogStore, key string, token []byte, game string, account quota.Allowance) (snapshot, error) {
	rows, err := c.load(ctx, game, account)
	now := time.Now().UTC()
	ttl := 30 * time.Minute
	for _, row := range rows {
		if row.Start.Sub(now) <= time.Hour {
			ttl = 15 * time.Minute
			break
		}
	}
	if c.Source == "ODDSLINK" {
		ttl = 4 * time.Minute
	}
	if err != nil {
		// Suppress a retry wave after an unavailable or malformed response.
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = store.PublishCatalog(save, key, token, []byte("null"), now.Add(time.Minute))
		return snapshot{}, err
	}
	b, err := json.Marshal(snapshot{Observed: now, Rows: rows})
	if err != nil {
		return snapshot{}, ErrInvalid
	}
	ok, err := store.PublishCatalog(ctx, key, token, b, now.Add(ttl))
	if err != nil {
		return snapshot{}, err
	}
	if !ok {
		return snapshot{}, ErrDeferred
	}
	return snapshot{Observed: now, Rows: rows}, nil
}

func readCatalog(b []byte, now time.Time) (snapshot, error) {
	var s snapshot
	if json.Unmarshal(b, &s) != nil {
		return snapshot{}, ErrInvalid
	}
	if s.Observed.IsZero() || s.Observed.After(now) {
		return snapshot{}, ErrDeferred
	}
	out := s.Rows[:0]
	for _, r := range s.Rows {
		if r.Start.After(now) {
			out = append(out, r)
		}
	}
	s.Rows = out
	return s, nil
}
