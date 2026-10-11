package telegram

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateCustomEmojiSetUploadsPictureWithCustomEmojiType(t *testing.T) {
	var gotPath string
	fields := map[string]string{}
	var fileBytes []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		for k, v := range r.MultipartForm.Value {
			fields[k] = v[0]
		}
		f, _, err := r.FormFile("emoji")
		if err != nil {
			t.Fatalf("emoji part missing: %v", err)
		}
		fileBytes, _ = io.ReadAll(f)
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "TOKEN"}, server.Client())
	if err := client.CreateCustomEmojiSet(context.Background(), 42, "crests_cs2_1_by_bot", "Crests", []byte("png-bytes"), "🏳"); err != nil {
		t.Fatalf("create: %v", err)
	}

	if gotPath != "/botTOKEN/createNewStickerSet" {
		t.Fatalf("path = %q", gotPath)
	}
	if fields["user_id"] != "42" || fields["sticker_type"] != "custom_emoji" || fields["name"] != "crests_cs2_1_by_bot" {
		t.Fatalf("fields = %v", fields)
	}
	var stickers []inputSticker
	if err := json.Unmarshal([]byte(fields["stickers"]), &stickers); err != nil || len(stickers) != 1 {
		t.Fatalf("stickers = %q (%v)", fields["stickers"], err)
	}
	if stickers[0].Sticker != "attach://emoji" || stickers[0].Format != "static" || stickers[0].EmojiList[0] != "🏳" {
		t.Fatalf("sticker = %+v", stickers[0])
	}
	if string(fileBytes) != "png-bytes" {
		t.Fatalf("file = %q", fileBytes)
	}
}

func TestAddCustomEmojiToSetSendsOneSticker(t *testing.T) {
	var gotPath string
	fields := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = r.ParseMultipartForm(1 << 20)
		for k, v := range r.MultipartForm.Value {
			fields[k] = v[0]
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "TOKEN"}, server.Client())
	if err := client.AddCustomEmojiToSet(context.Background(), 7, "set_by_bot", []byte("x"), "🏳"); err != nil {
		t.Fatalf("add: %v", err)
	}
	if gotPath != "/botTOKEN/addStickerToSet" || fields["name"] != "set_by_bot" || fields["user_id"] != "7" {
		t.Fatalf("path=%q fields=%v", gotPath, fields)
	}
	if !strings.Contains(fields["sticker"], `"format":"static"`) {
		t.Fatalf("sticker = %q", fields["sticker"])
	}
}

func TestGetStickerSetReadsBackCustomEmojiIDs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"result":{"name":"s","title":"T","stickers":[{"custom_emoji_id":"111","emoji":"🏳","file_unique_id":"a"},{"custom_emoji_id":"222","emoji":"🏳","file_unique_id":"b"}]}}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "TOKEN"}, server.Client())
	set, err := client.GetStickerSet(context.Background(), "s")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(set.Stickers) != 2 || set.Stickers[1].CustomEmojiID != "222" {
		t.Fatalf("set = %+v", set)
	}
}

func TestStickerSetErrorsAreRecognised(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: STICKERSET_INVALID"}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "SECRET"}, server.Client())
	_, err := client.GetStickerSet(context.Background(), "nope")
	apiErr, ok := err.(*APIError)
	if !ok || !apiErr.IsStickerSetMissing() {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("error leaks the token: %v", err)
	}
	full := &APIError{Message: "Bad Request: STICKERS_TOO_MUCH"}
	if !full.IsStickerSetFull() {
		t.Fatal("full set not recognised")
	}
}
