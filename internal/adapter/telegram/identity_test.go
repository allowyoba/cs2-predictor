package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type identityTransport func(*http.Request) (*http.Response, error)

func (f identityTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestIdentityRetriesOnlyTransientReadFailures(t *testing.T) {
	const ok = `{"ok":true,"result":{"id":42,"is_bot":true,"username":"predictor_bot"}}`
	quarter := 250 * time.Millisecond
	for _, tc := range []struct {
		name, method string
		code         int
		fail         string
		failures     int
		delays       []time.Duration
		success      bool
	}{
		{"transport", "getMe", 0, "", 1, []time.Duration{quarter}, true},
		{"bad gateway", "getMe", 502, "html", 2, []time.Duration{quarter, 2 * quarter}, true},
		{"empty", "getMe", 200, "", 1, []time.Duration{quarter}, true},
		{"api unavailable", "getMe", 200, `{"ok":false,"error_code":503}`, 1, []time.Duration{quarter}, true},
		{"bounded", "getMe", 502, "", 9, []time.Duration{quarter, 2 * quarter, 4 * quarter}, false},
		{"unauthorized", "getMe", 401, `{"ok":false,"error_code":401}`, 1, nil, false},
		{"invalid token", "getMe", 403, "not json", 1, nil, false},
		{"bad credentials", "getMe", 200, `{"ok":false,"error_code":401}`, 1, nil, false},
		{"rate limit", "getMe", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":2}}`, 1, []time.Duration{2 * time.Second}, true},
		{"no write retry", "sendMessage", 0, "", 1, nil, false},
		{"no poll retry", "sendPoll", 502, "", 1, nil, false},
		{"no media retry", "sendPhoto", 200, `{"ok":false,"error_code":502}`, 1, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var delays []time.Duration
			var calls int
			cl := NewClient(Config{BaseURL: "https://example.invalid", Token: "secret-material"}, &http.Client{Transport: identityTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if !strings.HasSuffix(req.URL.Path, "/"+tc.method) {
					t.Fatal("wrong API method")
				}
				status, body := tc.code, tc.fail
				if calls > tc.failures {
					status, body = http.StatusOK, ok
				}
				if status == 0 {
					return nil, fmt.Errorf("private URL %s", req.URL)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})})
			cl.sleep = func(ctx context.Context, d time.Duration) error {
				deadline, bounded := ctx.Deadline()
				if !bounded || time.Until(deadline) > 35*time.Second {
					t.Fatal("unbounded identity read")
				}
				delays = append(delays, d)
				return nil
			}
			var err error
			if tc.method == "getMe" {
				var user User
				user, err = cl.GetMe(context.Background())
				if err == nil && user.Username == nil {
					t.Fatal("missing identity")
				}
			} else {
				_, err = cl.Call(context.Background(), tc.method, nil)
			}
			if (err == nil) != tc.success || calls != len(tc.delays)+1 || !slices.Equal(delays, tc.delays) {
				t.Fatalf("calls=%d delays=%v success=%v", calls, delays, err == nil)
			}
			if err != nil && strings.Contains(err.Error(), "secret-material") {
				t.Fatal("request URL in error")
			}
		})
	}
}

func TestIdentityCancellationInterruptsBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls int
	client := NewClient(Config{BaseURL: "https://example.invalid", Token: "test"}, &http.Client{Transport: identityTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		cancel()
		return nil, context.Canceled
	})})
	if _, err := client.GetMe(ctx); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal("cancellation did not interrupt identity retry")
	}
}
