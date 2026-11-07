package openrouter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cs2predictor/internal/domain/aipredictor"
	"cs2predictor/internal/domain/competition"
)

func TestFreeOnlyStrictForecast(t *testing.T) {
	for _, tc := range []struct {
		name, price, answer, finish string
		status                      int
		wantOK                      bool
	}{
		{"valid", "0", `{"first":2,"second":1,"reason":"form","facts":[],"missing":[]}`, "stop", 200, true},
		{"paid", "0.01", `{}`, "stop", 200, false},
		{"invalid score", "0", `{"first":7,"second":0,"reason":"form"}`, "stop", 200, false},
		{"extra field", "0", `{"first":2,"second":1,"reason":"form","tool":"run"}`, "stop", 200, false},
		{"truncated", "0", `{"first":2,"second":1,"reason":"form"}`, "length", 200, false},
		{"rate limit", "0", `{}`, "stop", 429, false},
		{"multiple JSON", "0", `{"first":2,"second":1,"reason":"form"} {}`, "stop", 200, false},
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
						AllowFallbacks bool           `json:"allow_fallbacks"`
						MaxPrice       map[string]int `json:"max_price"`
					} `json:"provider"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				if payload.Model != aipredictor.Model || !strings.HasSuffix(payload.Model, ":free") || payload.Provider.AllowFallbacks || len(payload.Provider.MaxPrice) != 2 || payload.Provider.MaxPrice["prompt"] != 0 || payload.Provider.MaxPrice["completion"] != 0 {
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
			if tc.price != "0" && called != 0 {
				t.Fatal("paid model requested")
			}
		})
	}
}
