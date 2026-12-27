package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSetChatMenuButton(t *testing.T) {
	for _, appURL := range []string{"", " \t\n ", "https://example.test/app/", "  https://example.test/app/  "} {
		t.Run(appURL, func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			client := NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
			if err := client.SetChatMenuButton(context.Background(), appURL); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 {
				t.Fatalf("menu requests: %d", len(*calls))
			}
			call := (*calls)[0]
			if call["__method"] != "setChatMenuButton" || call["chat_id"] != nil {
				t.Fatalf("unexpected menu scope: %+v", call)
			}
			raw, err := json.Marshal(call["menu_button"])
			if err != nil {
				t.Fatal(err)
			}
			var menu chatMenuButton
			if err := json.Unmarshal(raw, &menu); err != nil {
				t.Fatal(err)
			}
			if appURL == "" || appURL == " \t\n " {
				if string(raw) != `{"type":"commands"}` {
					t.Fatalf("disabled app must restore commands: %s", raw)
				}
			} else if menu.Type != "web_app" || menu.Text != "Mini App" || menu.WebApp == nil || menu.WebApp.URL != "https://example.test/app/" {
				t.Fatalf("invalid app menu: %+v", menu)
			}
		})
	}
}

func TestSetChatMenuButtonReturnsAPIFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"invalid menu"}`))
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
	err := client.SetChatMenuButton(context.Background(), "https://example.test/app/")
	var apiError *APIError
	if !errors.As(err, &apiError) || apiError.Method != "setChatMenuButton" {
		t.Fatalf("menu failure not returned: %v", err)
	}
}
