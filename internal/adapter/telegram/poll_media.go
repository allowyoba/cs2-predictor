package telegram

import (
	"context"
	"encoding/json"
	"errors"
)

// Only an explicit media rejection is safe to retry as a plain poll.
func callPoll(ctx context.Context, client *Client, payload map[string]any) (json.RawMessage, error) {
	raw, err := client.Call(ctx, "sendPoll", payload)
	var api *APIError
	if err == nil || payload["media"] == nil || !errors.As(err, &api) || !mediaRefused(api) {
		return raw, err
	}
	retry := make(map[string]any, len(payload))
	for key, value := range payload {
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
