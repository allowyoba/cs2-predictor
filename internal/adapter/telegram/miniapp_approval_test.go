package telegram

import (
	"context"
	"testing"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

type approvalChats struct {
	*fakeChats
	policy   string
	status   chat.MiniAppStatus
	writes   int
	requests int
}

func (s *approvalChats) BotSetting(context.Context, common.BotSettingKey) (string, error) {
	return s.policy, nil
}
func (s *approvalChats) SetBotSetting(_ context.Context, _ common.BotSettingKey, value string, _ common.UserID) error {
	s.policy = value
	s.writes++
	return nil
}
func (s *approvalChats) MiniAppAccess(_ context.Context, id common.UserID) (*chat.MiniAppAccess, error) {
	return &chat.MiniAppAccess{UserID: id, Status: s.status}, nil
}
func (s *approvalChats) RequestMiniAppAccess(context.Context, common.UserID, time.Time) error {
	s.requests++
	return nil
}
func (s *approvalChats) DecideMiniAppAccess(context.Context, common.UserID, chat.MiniAppStatus, common.UserID, time.Time) error {
	return nil
}
func (s *approvalChats) PendingMiniAppRequests(context.Context, int) ([]chat.MiniAppAccess, error) {
	return nil, nil
}

func TestMiniAppApprovalToggleRootOnly(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	store := &approvalChats{fakeChats: chats, status: chat.MiniAppDenied}
	h.Chats = store
	h.TeamMatchOperatorChatIDs = []int64{1}
	ctx := context.Background()
	user := common.UserID{Value: 42}
	status, _ := h.miniAppStatusFor(ctx, user)
	if status != chat.MiniAppGranted {
		t.Fatal("default approval must be off")
	}
	target := replyTarget{chatID: common.ChatID{Value: 1}}
	if err := h.toggleMiniAppApproval(ctx, target, user, common.LocaleRU); err != nil {
		t.Fatal(err)
	}
	if store.writes != 0 {
		t.Fatal("non-root changed global access policy")
	}
	if err := h.toggleMiniAppApproval(ctx, target, common.UserID{Value: 1}, common.LocaleRU); err != nil {
		t.Fatal(err)
	}
	if store.policy != "true" {
		t.Fatal("approval not enabled")
	}
	status, _ = h.miniAppStatusFor(ctx, user)
	if status != chat.MiniAppDenied {
		t.Fatal("stored decisions must apply when enabled")
	}
	if err := h.toggleMiniAppApproval(ctx, target, common.UserID{Value: 1}, common.LocaleRU); err != nil {
		t.Fatal(err)
	}
	status, _ = h.miniAppStatusFor(ctx, user)
	if status != chat.MiniAppGranted || store.policy != "false" {
		t.Fatal("approval not disabled")
	}
}
