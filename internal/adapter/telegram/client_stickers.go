package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
)

// The sticker-set methods are the only ones that need a file upload next to
// JSON fields, and the only ones where a failure is worth telling apart from
// a transport error: "set is full" and "name taken" are answers, not faults.
// They share one multipart sender rather than growing SendPhoto's.

// customEmojiStickerFormat is the only format this bot uploads. A static
// PNG is what a crest already is; animated and video emoji would need
// pictures nobody here publishes.
const customEmojiStickerFormat = "static"

// inputSticker mirrors Telegram's InputSticker. Sticker is "attach://<part>"
// so the picture rides in the same request as its description.
type inputSticker struct {
	Sticker   string   `json:"sticker"`
	Format    string   `json:"format"`
	EmojiList []string `json:"emoji_list"`
}

// Sticker is the part of Telegram's Sticker this bot reads back: the id a
// message cites, and the emoji that stands in where it can't be shown.
type Sticker struct {
	CustomEmojiID string `json:"custom_emoji_id"`
	Emoji         string `json:"emoji"`
	FileUniqueID  string `json:"file_unique_id"`
}

// StickerSet is a custom-emoji set as Telegram reports it.
type StickerSet struct {
	Name     string    `json:"name"`
	Title    string    `json:"title"`
	Stickers []Sticker `json:"stickers"`
}

// CreateCustomEmojiSet makes a new custom-emoji set owned by userID with one
// emoji in it. Telegram requires name to end in "_by_<bot username>"; the
// caller builds it, because only the caller knows the username.
func (c *Client) CreateCustomEmojiSet(ctx context.Context, userID int64, name, title string, png []byte, fallbackEmoji string) error {
	stickers, err := json.Marshal([]inputSticker{{
		Sticker: "attach://emoji", Format: customEmojiStickerFormat, EmojiList: []string{fallbackEmoji},
	}})
	if err != nil {
		return &APIError{Method: "createNewStickerSet", Message: "encode createNewStickerSet payload failed"}
	}
	_, err = c.callMultipart(ctx, "createNewStickerSet", map[string]string{
		"user_id":      strconv.FormatInt(userID, 10),
		"name":         name,
		"title":        title,
		"sticker_type": "custom_emoji",
		"stickers":     string(stickers),
	}, "emoji", png)
	return err
}

// AddCustomEmojiToSet appends one emoji to a set this bot created.
func (c *Client) AddCustomEmojiToSet(ctx context.Context, userID int64, name string, png []byte, fallbackEmoji string) error {
	sticker, err := json.Marshal(inputSticker{
		Sticker: "attach://emoji", Format: customEmojiStickerFormat, EmojiList: []string{fallbackEmoji},
	})
	if err != nil {
		return &APIError{Method: "addStickerToSet", Message: "encode addStickerToSet payload failed"}
	}
	_, err = c.callMultipart(ctx, "addStickerToSet", map[string]string{
		"user_id": strconv.FormatInt(userID, 10),
		"name":    name,
		"sticker": string(sticker),
	}, "emoji", png)
	return err
}

// GetStickerSet reads a set back. Telegram's answer to an upload carries no
// id, so the id of what was just added is learned by asking for the set.
func (c *Client) GetStickerSet(ctx context.Context, name string) (StickerSet, error) {
	raw, err := c.Call(ctx, "getStickerSet", map[string]any{"name": name})
	if err != nil {
		return StickerSet{}, err
	}
	var set StickerSet
	if err := json.Unmarshal(raw, &set); err != nil {
		return StickerSet{}, &APIError{Method: "getStickerSet", Message: "telegram getStickerSet returned an unparseable response"}
	}
	return set, nil
}

// IsStickerSetMissing matches getStickerSet's refusal for a set that doesn't
// exist (yet) — the signal to create it rather than extend it.
func (e *APIError) IsStickerSetMissing() bool {
	return e.isDescriptionContains("stickerset_invalid", "sticker set not found", "stickerset not found")
}

// IsStickerSetFull matches Telegram's refusal to add to a set at its limit:
// the signal to open the next set.
func (e *APIError) IsStickerSetFull() bool {
	return e.isDescriptionContains("stickers_too_much", "too many stickers", "sticker set is full")
}

// callMultipart sends fields plus one file part and returns the raw result,
// with the same token-free error contract as doCall.
func (c *Client) callMultipart(ctx context.Context, method string, fields map[string]string, fileField string, file []byte) (json.RawMessage, error) {
	if err := c.limiter.wait(ctx, 0); err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.config.Token) == "" {
		return nil, &APIError{Method: method, Message: "telegram token is not configured"}
	}

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	encodeErr := &APIError{Method: method, Message: fmt.Sprintf("encode %s form failed", method)}
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			return nil, encodeErr
		}
	}
	part, err := w.CreateFormFile(fileField, fileField+".png")
	if err != nil {
		return nil, encodeErr
	}
	if _, err := part.Write(file); err != nil {
		return nil, encodeErr
	}
	if err := w.Close(); err != nil {
		return nil, encodeErr
	}

	ctx, cancel := context.WithTimeout(ctx, doCallTimeout)
	defer cancel()
	url := fmt.Sprintf("%s/bot%s/%s", c.config.BaseURL, c.config.Token, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
	if err != nil {
		return nil, &APIError{Method: method, Message: fmt.Sprintf("build %s request failed", method)}
	}
	req.Header.Set("Content-Type", w.FormDataContentType())

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Never include err.Error(): it can contain the URL, and the URL the token.
		return nil, &APIError{Method: method, Message: fmt.Sprintf("telegram %s request failed", method)}
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil || len(respBody) == 0 {
		return nil, &APIError{Method: method, Message: fmt.Sprintf("empty response from %s", method)}
	}
	var envelope apiEnvelope
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return nil, &APIError{Method: method, Message: fmt.Sprintf("telegram %s returned an unparseable response", method)}
	}
	if !envelope.OK {
		apiErr := &APIError{Method: method, Message: fmt.Sprintf("telegram %s failed: %s", method, envelope.Description), ErrorCode: envelope.ErrorCode}
		if envelope.Parameters != nil {
			apiErr.RetryAfter = envelope.Parameters.RetryAfter
		}
		return nil, apiErr
	}
	return envelope.Result, nil
}
