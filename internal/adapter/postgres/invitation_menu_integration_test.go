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

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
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
	if _, _, err := invitations.CreateInvitation(ctx, common.NewRequestID(), inv); err != nil {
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

func TestInvitationCreationOnceAcrossRepositories(t *testing.T) {
	pool, ctx := newTestPool(t)
	group := common.ChatID{Value: -77}
	if _, err := pg.NewChatRepository(pool).Save(ctx, chat.Settings{ChatID: group, Active: true, Locale: common.LocaleEN, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	request := common.NewRequestID()
	now := time.Now().UTC().Truncate(time.Second)
	inv := chat.ModeratorInvitation{ChatID: group, CreatedBy: common.UserID{Value: 1}, CreatedAt: now, ExpiresAt: now.Add(time.Hour), Permissions: chat.PresetStatsOnly()}
	type result struct {
		saved   *chat.ModeratorInvitation
		created bool
		err     error
	}
	ready := make(chan struct{})
	results := make(chan result, 6)
	for range 6 {
		go func() {
			candidate := inv
			candidate.Token = common.NewRequestID().String()
			<-ready
			saved, created, err := pg.NewInvitationRepository(pool).CreateInvitation(ctx, request, candidate)
			results <- result{saved, created, err}
		}()
	}
	close(ready)
	count := 0
	var token string
	for range 6 {
		r := <-results
		if r.err != nil || r.saved == nil {
			t.Error("could not recover invitation")
			continue
		}
		if r.created {
			count++
		}
		if token == "" {
			token = r.saved.Token
		}
		if r.saved.Token != token || !r.saved.ExpiresAt.Equal(inv.ExpiresAt) || len(r.saved.Permissions) != 1 || r.saved.Permissions[0] != chat.PermissionViewStats {
			t.Error("inconsistent invitation")
		}
	}
	if count != 1 {
		t.Fatalf("created %d invitations", count)
	}
	repo := pg.NewInvitationRepository(pool)
	inv.Token = common.NewRequestID().String()
	inv.ExpiresAt = now.Add(24 * time.Hour)
	inv.CreatedBy.Value = 2
	if saved, _, err := repo.CreateInvitation(ctx, request, inv); !errors.Is(err, chat.ErrAccessDenied) || saved != nil {
		t.Fatal("invitation exposed to another administrator")
	}
	inv.CreatedBy.Value = 1
	if ok, err := repo.RevokeInvitation(ctx, group, token); err != nil || !ok {
		t.Fatal("revoke failed")
	}
	saved, created, err := repo.CreateInvitation(ctx, request, inv)
	if err != nil || created || saved == nil || saved.RevokedAt == nil || !saved.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatal("retry revived or extended revoked invitation")
	}
	if _, created, err := repo.CreateInvitation(ctx, common.NewRequestID(), inv); err != nil || !created {
		t.Fatal("fresh confirmation blocked")
	}
}
