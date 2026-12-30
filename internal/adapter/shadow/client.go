// Package shadow samples provider coverage independently of scoring and publication.
package shadow

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"cybersport-predictor/internal/platform/quota"
)

type Budget interface {
	ReserveShadow(context.Context, quota.Request) (int64, error)
	FinishShadow(context.Context, string, int64, int64) error
	DeferProvider(context.Context, string, time.Time) error
}

type Client struct {
	Budget    Budget
	Transport http.RoundTripper
}

var (
	ErrDeferred = errors.New("shadow source deferred")
	ErrInvalid  = errors.New("invalid shadow response")
)

// fetch accepts only requests built by the individual adapters. Do not follow redirects with credentials.
func (c Client) fetch(ctx context.Context, req *http.Request, cost quota.Request) ([]byte, error) {
	if !trustedEndpoint(req, cost.Provider) || cost.AccountCheck && !usageEndpoint(req) {
		return nil, ErrInvalid
	}
	if c.Budget == nil {
		return nil, ErrDeferred
	}
	id, err := c.Budget.ReserveShadow(ctx, cost)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, ErrDeferred
	}
	req.Header.Set("Accept-Encoding", "gzip")
	httpClient := http.Client{Transport: c.Transport, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := httpClient.Do(req.WithContext(ctx)) // #nosec G704 -- fixed HTTPS origin checked by trustedEndpoint, redirects disabled.
	if err != nil {
		return nil, c.deferSource(ctx, cost.Provider, time.Now().Add(time.Minute))
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		fallback := time.Minute
		if res.StatusCode == 401 || res.StatusCode == 403 || res.StatusCode == 402 {
			fallback = 24 * time.Hour
		}
		return nil, c.deferSource(ctx, cost.Provider, quota.RetryAt(res.Header.Get("Retry-After"), time.Now(), fallback))
	}
	return c.readResponse(ctx, res, id, cost)
}

func (c Client) readResponse(ctx context.Context, res *http.Response, id int64, cost quota.Request) ([]byte, error) {
	if res.ContentLength > cost.MaxBytes || res.Uncompressed {
		return nil, ErrInvalid
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, cost.MaxBytes+1))
	if err != nil || int64(len(b)) > cost.MaxBytes {
		return nil, ErrInvalid
	}
	if err = c.Budget.FinishShadow(ctx, cost.Provider, id, int64(len(b))); err != nil {
		return nil, err
	}
	if cost.AccountCheck && res.Header.Get("X-Requests-Last") != "0" {
		return nil, c.deferSource(ctx, cost.Provider, time.Now().Add(24*time.Hour))
	}
	return decode(b, res.Header.Get("Content-Encoding"))
}

func (c Client) deferSource(ctx context.Context, source string, until time.Time) error {
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := c.Budget.DeferProvider(save, source, until); err != nil {
		return err
	}
	return ErrDeferred
}

func decode(b []byte, encoding string) ([]byte, error) {
	switch encoding {
	case "", "identity":
		return b, nil
	case "gzip":
		r, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, ErrInvalid
		}
		defer func() { _ = r.Close() }()
		const maxSize = 32 << 20
		body, err := io.ReadAll(io.LimitReader(r, maxSize+1))
		if err != nil || len(body) > maxSize {
			return nil, ErrInvalid
		}
		return body, nil
	default:
		return nil, ErrInvalid
	}
}

func trustedEndpoint(req *http.Request, provider string) bool {
	if req.URL == nil || req.URL.Scheme != "https" || req.URL.User != nil || req.Host != req.URL.Host {
		return false
	}
	switch provider {
	case "MOVIODDS":
		return req.URL.Host == "moviodds.com"
	case "PROPLINE":
		return req.URL.Host == "api.prop-line.com"
	case "ODDSLINK":
		return req.URL.Host == "oddslink.app"
	case "START.GG":
		return req.URL.Host == "api.start.gg"
	}
	return false
}
