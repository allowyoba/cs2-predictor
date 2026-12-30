package telegram

import (
	"context"
	"cybersport-predictor/internal/platform/matchcard"
	"encoding/json"
	"log/slog"
	"testing"
)

type mediaFilesFake struct {
	file string
	bot  int64
	kind string
}

func (f *mediaFilesFake) FindMediaFile(context.Context, string, int64, string) (string, error) {
	return f.file, nil
}
func (f *mediaFilesFake) SaveMediaFile(_ context.Context, _ string, bot int64, kind, id string) error {
	f.file = id
	f.bot = bot
	f.kind = kind
	return nil
}
func TestPollMediaReusesTelegramFileID(t *testing.T) {
	files := &mediaFilesFake{}
	m := &CardManager{Files: files, Client: NewClient(Config{Token: "123:test"}, nil), Log: slog.Default()}
	media := matchcard.Media{Data: []byte("GIF89a-test"), MIME: "image/gif", Filename: "card.gif"}
	first := map[string]any{}
	if err := m.attachPollMedia(context.Background(), first, media); err != nil {
		t.Fatal(err)
	}
	if _, ok := first["poll_card"].(inputFile); !ok {
		t.Fatal("first send must upload")
	}
	m.rememberMedia(context.Background(), stringValue(first["_media_key"]), "animation", json.RawMessage(`{"poll":{"media":{"animation":{"file_id":"stored-animation"}}}}`))
	next := map[string]any{}
	if err := m.attachPollMedia(context.Background(), next, media); err != nil {
		t.Fatal(err)
	}
	if next["media"].(map[string]any)["media"] != "stored-animation" || next["poll_card"] != nil || files.bot != 123 {
		t.Fatalf("cached ID not reused: %v", next)
	}
	m.rememberMedia(context.Background(), "key", "animation", json.RawMessage(`{"rich_message":{"blocks":[{"type":"animation","animation":{"file_id":"rich-animation"}}]}}`))
	if files.file != "rich-animation" {
		t.Fatal("rich media ID not saved")
	}
}
