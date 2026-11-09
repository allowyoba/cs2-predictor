package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Only an explicit media rejection is safe to retry as a plain poll.
func callPoll(ctx context.Context, client *Client, payload map[string]any) (json.RawMessage, error) {
	clean := make(map[string]any, len(payload))
	for key, value := range payload {
		if !strings.HasPrefix(key, "_") {
			clean[key] = value
		}
	}
	raw, err := client.Call(ctx, "sendPoll", clean)
	var api *APIError
	if err == nil || payload["media"] == nil || !errors.As(err, &api) || !mediaRefused(api) {
		return raw, err
	}
	if upload := uploadPollFallback(payload, clean); upload != nil {
		raw, err = client.Call(ctx, "sendPoll", upload)
		if err == nil || !errors.As(err, &api) || !mediaRefused(api) {
			return raw, err
		}
	}
	retry := make(map[string]any, len(payload))
	for key, value := range clean {
		if key == "media" {
			continue
		}
		if _, file := value.(inputFile); !file {
			retry[key] = value
		}
	}
	return client.Call(ctx, "sendPoll", retry)
}
func mediaRefused(api *APIError) bool {
	return api.ErrorCode == 400 && api.isDescriptionContains("photos_forbidden", "animations_forbidden", "gifs_forbidden", "media type", "not enough rights to send", "file is too big", "wrong file", "media_empty", "media invalid", "failed to get http url content", "wrong type of the web page content", "media not supported", "media_invalid", "media_type_invalid", "wrong http url specified")
}

func uploadPollFallback(payload, clean map[string]any) map[string]any {
	media, ok := clean["media"].(map[string]any)
	if !ok {
		return nil
	}
	fallback, ok := payload["_media_fallback"].(inputFile)
	if !ok || media["media"] == "attach://poll_card" {
		return nil
	}
	upload := make(map[string]any, len(clean))
	for key, value := range clean {
		upload[key] = value
	}
	upload["media"] = map[string]any{"type": media["type"], "media": "attach://poll_card"}
	upload["poll_card"] = fallback
	return upload
}
