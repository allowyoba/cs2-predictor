package telegram

import (
	"context"
	"crypto/sha256"
	"cybersport-predictor/internal/platform/matchcard"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type skipMediaCache struct{}

type MediaFiles interface {
	FindMediaFile(context.Context, string, int64, string) (string, error)
	SaveMediaFile(context.Context, string, int64, string, string) error
}

func mediaKey(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (m *CardManager) mediaFile(ctx context.Context, media matchcard.Media, kind string) (string, string) {
	key := mediaKey(media.Data)
	if m.Files == nil || ctx.Value(skipMediaCache{}) == true {
		return key, ""
	}
	id, err := m.Files.FindMediaFile(ctx, key, m.botID(), kind)
	if err != nil {
		m.Log.WarnContext(ctx, "media file cache read failed", "error", err)
	}
	return key, id
}
func (m *CardManager) botID() int64 {
	return m.Client.botID()
}
func (c *Client) botID() int64 {
	id, _ := strconv.ParseInt(strings.SplitN(c.config.Token, ":", 2)[0], 10, 64)
	return id
}
func (m *CardManager) rememberMedia(ctx context.Context, key, kind string, raw json.RawMessage) {
	if m.Files == nil || key == "" {
		return
	}
	type fileRef struct {
		FileID string `json:"file_id"`
	}
	type mediaRef struct {
		Animation fileRef   `json:"animation"`
		Photo     []fileRef `json:"photo"`
	}
	var message struct {
		mediaRef
		RichMessage *struct {
			Blocks []mediaRef `json:"blocks"`
		} `json:"rich_message"`
		Poll *struct {
			Media mediaRef `json:"media"`
		} `json:"poll"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		return
	}
	media := message.mediaRef
	if message.Poll != nil {
		media = message.Poll.Media
	}
	if message.RichMessage != nil && len(message.RichMessage.Blocks) > 0 {
		media = message.RichMessage.Blocks[0]
	}
	file := ""
	if kind == "animation" {
		file = media.Animation.FileID
	}
	if kind == "photo" && len(media.Photo) > 0 {
		file = media.Photo[len(media.Photo)-1].FileID
	}
	if file == "" {
		return
	}
	if err := m.Files.SaveMediaFile(ctx, key, m.botID(), kind, file); err != nil {
		m.Log.WarnContext(ctx, "media file cache write failed", "error", err)
	}
}
func (m *CardManager) attachPollMedia(ctx context.Context, payload map[string]any, media matchcard.Media) error {
	kind := "photo"
	if media.MIME == "image/gif" {
		kind = "animation"
	}
	key, file := m.mediaFile(ctx, media, kind)
	payload["_media_fallback"] = inputFile{Name: media.Filename, Data: media.Data}
	payload["_media_key"] = key
	payload["_media_kind"] = kind
	if file == "" {
		file = "attach://poll_card"
		payload["poll_card"] = inputFile{Name: media.Filename, Data: media.Data}
	}
	payload["media"] = map[string]any{"type": kind, "media": file}
	return nil
}
