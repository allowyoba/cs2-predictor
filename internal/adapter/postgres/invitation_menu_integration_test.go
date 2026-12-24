//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/adapter/telegram"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

type invitationChats struct {
	*pg.ChatRepository
	failure error
}

func (s *invitationChats) AddModerator(ctx context.Context, m chat.Moderator) error {
	if err := s.ChatRepository.AddModerator(ctx, m); err != nil {
		return err
	}
	return s.failure
}

type invitationRoles struct{}

func (invitationRoles) Role(_ context.Context, _ common.ChatID, user common.UserID) (chat.MemberRole, error) {
	if user.Value == 1 {
		return chat.RoleOwner, nil
	}
	return chat.RoleMember, nil
}

func TestInvitationAndModeratorCommitTogether(t *testing.T) {
	pool, ctx := newTestPool(t)
	failure := errors.New("simulated failure after saving permissions")
	chats := &invitationChats{ChatRepository: pg.NewChatRepository(pool), failure: failure}
	invitations := pg.NewInvitationRepository(pool)
	id := common.ChatID{Value: -77}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Title: "Example", Active: true, Locale: common.LocaleEN, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	inv := chat.ModeratorInvitation{ChatID: id, Token: "example-invitation", CreatedBy: common.UserID{Value: 1}, CreatedAt: now, ExpiresAt: now.Add(time.Hour), Permissions: chat.PresetStatsOnly()}
	if err := invitations.CreateInvitation(ctx, inv); err != nil {
		t.Fatal(err)
	}
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("Mini App invitation sent a Telegram message")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	h := &telegram.UpdateHandler{
		Chats: chats, Invitations: invitations, Authorization: chat.NewAuthorizationService(chats, invitationRoles{}),
		Client: telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "test"}, server.Client()),
		Texts:  texts, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Clock: common.FixedClock(now),
	}
	accept := func(user int64) error {
		_, err := h.Menu(ctx, common.UserID{Value: user}, common.LocaleEN, common.MenuAction{Callback: "invite:accept:" + inv.Token})
		return err
	}
	if err := accept(2); !errors.Is(err, failure) {
		t.Fatalf("expected simulated write failure, got %v", err)
	}
	after, err := invitations.Invitation(ctx, inv.Token)
	if err != nil || after == nil || after.Status(now) != chat.InvitationPending {
		t.Fatal("failed grant consumed the invitation")
	}
	if granted, err := chats.IsModerator(ctx, id, common.UserID{Value: 2}); err != nil || granted {
		t.Fatal("failed grant persisted")
	}
	chats.failure = nil
	var wg sync.WaitGroup
	for user := int64(2); user <= 9; user++ {
		wg.Go(func() {
			if err := accept(user); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	after, err = invitations.Invitation(ctx, inv.Token)
	if err != nil || after == nil || after.UsedBy == nil {
		t.Fatal("no successful claim")
	}
	moderators, err := chats.ListModerators(ctx, id)
	if err != nil || len(moderators) != 1 || moderators[0].UserID != *after.UsedBy || len(moderators[0].Permissions) != 1 || moderators[0].Permissions[0] != chat.PermissionViewStats {
		t.Fatal("claim and moderator permissions diverged")
	}
}
