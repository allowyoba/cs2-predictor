package openrouter

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/aipredictor"
	"cybersport-predictor/internal/domain/competition"
)

func TestFreeOnlyStrictForecast(t *testing.T) {
	for _, tc := range []struct {
		name, price, answer, finish string
		status                      int
		wantOK                      bool
		wantError                   error
	}{
		{"valid", "0", `{"first":2,"second":1,"reason":"form","facts":[],"missing":[]}`, "stop", 200, true, nil},
		{"paid", "0.01", `{}`, "stop", 200, false, aipredictor.ErrProviderRejected},
		{"invalid score", "0", `{"first":7,"second":0,"reason":"form"}`, "stop", 200, false, aipredictor.ErrInvalidAnswer},
		{"extra field", "0", `{"first":2,"second":1,"reason":"form","tool":"run"}`, "stop", 200, false, aipredictor.ErrInvalidAnswer},
		{"truncated", "0", `{"first":2,"second":1,"reason":"form"}`, "length", 200, false, aipredictor.ErrIncompleteResponse},
		{"rate limit", "0", `{}`, "stop", 429, false, nil},
		{"invalid key", "0", `{}`, "stop", 401, false, aipredictor.ErrProviderRejected},
		{"multiple JSON", "0", `{"first":2,"second":1,"reason":"form"} {}`, "stop", 200, false, aipredictor.ErrInvalidAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-key" {
					t.Error("missing authorization")
				}
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/models" {
					_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
						map[string]any{"id": "other/model", "pricing": map[string]any{"prompt": 7, "overrides": []any{map[string]any{"context_length": 123}}}},
						map[string]any{"id": aipredictor.Model, "pricing": map[string]any{"prompt": tc.price, "completion": "0", "overrides": []any{}}},
					}})
					return
				}
				called++
				var payload struct {
					Model    string `json:"model"`
					Provider struct {
						AllowFallbacks bool              `json:"allow_fallbacks"`
						MaxPrice       map[string]string `json:"max_price"`
					} `json:"provider"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if payload.Model != aipredictor.Model || !strings.HasSuffix(payload.Model, ":free") || payload.Provider.AllowFallbacks || len(payload.Provider.MaxPrice) != 3 || payload.Provider.MaxPrice["request"] != "0" || payload.Provider.MaxPrice["prompt"] != "0" || payload.Provider.MaxPrice["completion"] != "0" {
					t.Errorf("unsafe routing %+v", payload)
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": tc.finish, "message": map[string]string{"content": tc.answer}}}})
			}))
			defer server.Close()
			client := &Client{HTTP: server.Client(), Key: "test-key", BaseURL: server.URL}
			_, err := client.Predict(context.Background(), aipredictor.Input{Allowed: []competition.MatchScore{{First: 2, Second: 1}}})
			if (err == nil) != tc.wantOK {
				t.Fatalf("unexpected result %v", err)
			}
			if tc.wantError != nil && !errors.Is(err, tc.wantError) {
				t.Fatalf("incorrect failure classification: %v, want %v", err, tc.wantError)
			}
			if tc.status == http.StatusTooManyRequests && errors.Is(err, aipredictor.ErrProviderRejected) {
				t.Fatalf("rate limit incorrectly marked permanent: %v", err)
			}
			if tc.price != "0" && called != 0 {
				t.Fatal("paid model requested")
			}
		})
	}
}

func TestFreeRemaining(t *testing.T) {
	for _, tc := range []struct {
		body string
		n    int
		fail bool
	}{
		{`{"data":{"is_free_tier":true,"free_model_daily_requests":{"used":49,"limit":100,"remaining":51}}}`, 1, false},
		{`{"data":{"is_free_tier":true,"free_model_daily_requests":{"used":1,"limit":50,"remaining":0}}}`, 0, false},
		{`{"data":{"is_free_tier":true}}`, 0, true},
		{`{"data":{"is_free_tier":false,"free_model_daily_requests":{"used":1,"limit":50,"remaining":49}}}`, 0, true},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/key" {
				t.Error("unexpected request")
			}
			_, _ = w.Write([]byte(tc.body))
		}))
		c := Client{BaseURL: server.URL, HTTP: server.Client()}
		n, err := c.FreeRemaining(t.Context())
		server.Close()
		if n != tc.n || (err != nil) != tc.fail {
			t.Fatalf("remaining %d err %v", n, err)
		}
	}
}

type retryBudget struct{ until time.Time }

func (b *retryBudget) ProviderBackoff(_ context.Context, _ string, now time.Time) (bool, error) {
	return b.until.After(now), nil
}
func (b *retryBudget) DeferProvider(ctx context.Context, _ string, until time.Time) error {
	b.until = until
	return ctx.Err()
}

func TestSharedFailureWindow(t *testing.T) {
	for _, tc := range []struct {
		code    int
		header  string
		minWait time.Duration
	}{
		{401, "", 5 * time.Minute}, {402, "", 5 * time.Minute}, {403, "", 5 * time.Minute}, {429, "180", 3 * time.Minute}, {503, "180", 3 * time.Minute}, {500, "", time.Minute}, {408, "", time.Minute},
	} {
		t.Run(http.StatusText(tc.code), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", tc.header)
				w.WriteHeader(tc.code)
			}))
			defer server.Close()
			b := &retryBudget{}
			before := time.Now()
			for range 2 {
				c := Client{BaseURL: server.URL, HTTP: server.Client(), Key: "fixture", Budget: b}
				if _, err := c.FreeRemaining(t.Context()); err == nil {
					t.Fatal("failed account check accepted")
				}
			}
			if calls.Load() != 1 || b.until.Before(before.Add(tc.minWait)) {
				t.Fatal("backoff missing or shortened")
			}
		})
	}
}

func TestNoRedirectOrCredentialReplay(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/key" {
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			return
		}
		t.Error("followed redirect")
	}))
	defer server.Close()
	c := Client{BaseURL: server.URL, HTTP: server.Client(), Key: "fixture"}
	if _, err := c.FreeRemaining(t.Context()); err == nil || calls.Load() != 1 {
		t.Fatal("unexpected account redirect")
	}
}

func TestFreeTextPricing(t *testing.T) {
	for _, tc := range []struct {
		extra string
		want  bool
	}{
		{`"request":"0","input_cache_read":"0","overrides":[]`, true},
		{`"request":"1"`, false},
		{`"request":null`, false},
		{`"internal_reasoning":"0.001"`, false},
		{`"input_cache_write":"0.0001"`, false},
		{`"overrides":[{"prompt":"1"}]`, false},
	} {
		raw := json.RawMessage(`{"prompt":"0","completion":"0",` + tc.extra + "}")
		if freeTextPricing(raw) != tc.want {
			t.Errorf("unexpected pricing decision for %s", tc.extra)
		}
	}
}

func TestSharedTransportFailureWindow(t *testing.T) {
	for _, mode := range []string{"disconnect", "truncated", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				switch mode {
				case "disconnect":
					panic(http.ErrAbortHandler)
				case "truncated":
					_, _ = w.Write([]byte(`{"data":`))
				case "invalid":
					_, _ = w.Write([]byte("invalid"))
				}
			}))
			defer server.Close()
			b := &retryBudget{}
			before := time.Now()
			for range 2 {
				c := Client{BaseURL: server.URL, HTTP: server.Client(), Budget: b}
				if _, err := c.FreeRemaining(t.Context()); err == nil {
					t.Fatal("broken response accepted")
				}
			}
			if calls.Load() != 1 || b.until.Before(before.Add(time.Minute)) {
				t.Fatal("missing shared delay")
			}
		})
	}
}

func TestMatchCancellationDoesNotPauseProvider(t *testing.T) {
	b := &retryBudget{}
	c := Client{Budget: b}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(c.transportFailure(ctx, context.Canceled), context.Canceled) || !b.until.IsZero() {
		t.Fatal("local cancellation affected shared budget")
	}
}

func TestUnsafePreflightSharesPauseAcrossWorkers(t *testing.T) {
	for _, catalog := range []bool{false, true} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if catalog {
				_, _ = w.Write([]byte(`{"data":[]}`))
			} else {
				_, _ = w.Write([]byte(`{"data":{"is_free_tier":true}}`))
			}
		}))
		b := &retryBudget{}
		before := time.Now()
		for range 3 {
			c := Client{BaseURL: server.URL, HTTP: server.Client(), Budget: b}
			var err error
			if catalog {
				err = c.Prepare(t.Context())
			} else {
				_, err = c.FreeRemaining(t.Context())
			}
			if err == nil {
				t.Fatal("unverified account or catalog")
			}
		}
		server.Close()
		if calls.Load() != 1 || b.until.Before(before.Add(time.Minute)) {
			t.Fatal("unsafe preflight repeated")
		}
	}
}

func TestForecastRetryPayload(t *testing.T) {
	for _, profile := range []string{aipredictor.Profile, aipredictor.FastRetryProfile} {
		t.Run(profile, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload struct {
					Model     string          `json:"model"`
					Reasoning map[string]bool `json:"reasoning"`
					Messages  []struct {
						Content string `json:"content"`
					} `json:"messages"`
				}
				if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Model != aipredictor.Model || len(payload.Messages) != 2 {
					t.Error("wrong request")
					return
				}
				disabled, present := payload.Reasoning["enabled"]
				if disabled || present != (profile == aipredictor.FastRetryProfile) {
					t.Error("incorrect reasoning mode")
				}
				body := payload.Messages[1].Content
				if strings.Contains(body, "private-fixture") || !strings.Contains(body, "Team One") {
					t.Error("incorrect match projection")
				}
				_, _ = w.Write([]byte(`{"choices":[]}`))
			}))
			defer server.Close()
			team := &competition.Team{Name: "Team One", LogoURL: "private-fixture", HLTVLogoURL: "private-fixture", ExternalID: "private-fixture"}
			input := aipredictor.Input{Profile: profile, Match: competition.Match{FirstTeam: team, SecondTeam: team, Streams: []competition.Stream{{URL: "private-fixture"}}}}
			c := Client{BaseURL: server.URL, HTTP: server.Client(), checkedAt: time.Now()}
			_, err := c.Predict(t.Context(), input)
			if !errors.Is(err, aipredictor.ErrChoiceCount) || team.LogoURL == "" || len(input.Match.Streams) != 1 {
				t.Fatal("unexpected response or mutated input")
			}
		})
	}
}

func TestGatewayTimeoutPreservesRetryProfileAndPause(t *testing.T) {
	for _, code := range []int{408, 504, 503, 429} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "180")
				w.WriteHeader(code)
			}))
			defer server.Close()
			b := &retryBudget{}
			c := Client{BaseURL: server.URL, HTTP: server.Client(), Budget: b}
			before := time.Now()
			err := c.request(t.Context(), http.MethodPost, "/chat/completions", nil, nil)
			if err == nil || errors.Is(err, context.DeadlineExceeded) != (code == 408 || code == 504) || b.until.Before(before.Add(3*time.Minute)) {
				t.Fatal("incorrect timeout classification or pause")
			}
		})
	}
}

func TestTransportTimeoutKeepsPauseAndHidesCause(t *testing.T) {
	b := &retryBudget{}
	c := Client{Budget: b}
	before := time.Now()
	err := c.transportFailure(t.Context(), &net.OpError{Op: "private-fixture", Err: context.DeadlineExceeded})
	if err != context.DeadlineExceeded || b.until.Before(before.Add(time.Minute)) {
		t.Fatal("transport timeout lost or leaked")
	}
}

func TestForecastEnvelopeFailures(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
		pause      bool
	}{
		{"truncated", `{"choices":[{"message":{"content":"private-fixture"`, aipredictor.ErrIncompleteResponse, true},
		{"trailing", `{"choices":[]} {"choices":[]}`, aipredictor.ErrIncompleteResponse, true},
		{"missing finish", `{"choices":[{"message":{"content":"private-fixture"}}]}`, aipredictor.ErrIncompleteResponse, false},
		{"filtered among alternatives", `{"choices":[{"finish_reason":"stop"},{"finish_reason":"content_filter"}]}`, aipredictor.ErrContentFiltered, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.body)) }))
			defer server.Close()
			b := &retryBudget{}
			client := Client{BaseURL: server.URL, HTTP: server.Client(), Budget: b, checkedAt: time.Now()}
			_, err := client.Predict(t.Context(), aipredictor.Input{})
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "private-fixture") || (!b.until.IsZero()) != tc.pause {
				t.Fatal("incorrect failure classification, privacy or cooldown")
			}
		})
	}
}

func TestEnvelopeSizeAndTrailingContent(t *testing.T) {
	var envelope struct{}
	if err := decodeEnvelope(strings.NewReader("{} \r\n"), &envelope); err != nil {
		t.Fatal(err)
	}
	if err := decodeEnvelope(strings.NewReader("{}"+strings.Repeat(" ", 8<<20)), &envelope); !errors.Is(err, aipredictor.ErrIncompleteResponse) {
		t.Fatal("oversized envelope accepted")
	}
}
