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

func menuButtonPayload(appURL string) map[string]any {
	menu := chatMenuButton{Type: "commands"}
	if appURL = strings.TrimSpace(appURL); appURL != "" {
		menu = chatMenuButton{Type: "web_app", Text: "Mini App", WebApp: &WebAppInfo{URL: appURL}}
	}
	return map[string]any{"menu_button": menu}
}

func (c *Client) SetChatMenuButton(ctx context.Context, appURL string) error {
	_, err := c.Call(ctx, "setChatMenuButton", menuButtonPayload(appURL))
	return err
}
