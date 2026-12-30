package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
	"testing"
)

func TestNotificationPresetPreviewDoesNotWriteAndApplyPreservesPollSettings(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	ctx := context.Background()
	id := common.ChatID{Value: -123}
	settings := chat.Settings{ChatID: id, Locale: common.LocaleRU, Active: true}
	_, _ = chats.Save(ctx, settings)
	_ = chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatPinPolls), true)
	if err := h.notificationPresets(ctx, sendTarget(id, nil), settings, "basic", false); err != nil {
		t.Fatal(err)
	}
	prefs, _ := chats.NotifySettings(ctx, common.ScopeChat, id.Value)
	if len(prefs) != 1 {
		t.Fatal("preview mutated preferences")
	}
	if err := h.notificationPresets(ctx, sendTarget(id, nil), settings, "basic", true); err != nil {
		t.Fatal(err)
	}
	prefs, _ = chats.NotifySettings(ctx, common.ScopeChat, id.Value)
	if !prefs[string(common.ChatPinPolls)] || common.NotificationPresetName(prefs) != "basic" {
		t.Fatalf("preset apply: %+v", prefs)
	}
}
