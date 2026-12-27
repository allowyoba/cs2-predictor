package telegram

import (
	"context"
	"strings"
)

type chatMenuButton struct {
	Type   string      `json:"type"`
	Text   string      `json:"text,omitempty"`
	WebApp *WebAppInfo `json:"web_app,omitempty"`
}

func (c *Client) SetChatMenuButton(ctx context.Context, appURL string) error {
	menu := chatMenuButton{Type: "commands"}
	if appURL = strings.TrimSpace(appURL); appURL != "" {
		menu = chatMenuButton{Type: "web_app", Text: "Mini App", WebApp: &WebAppInfo{URL: appURL}}
	}
	_, err := c.Call(ctx, "setChatMenuButton", map[string]any{"menu_button": menu})
	return err
}
