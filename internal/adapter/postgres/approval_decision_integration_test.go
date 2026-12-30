//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

type approvalWrites struct {
	*pg.ChatRepository
	*pg.SubscriptionRepository
	failure       error
	beforeRemoval func()
}

func (w *approvalWrites) SetEnabledGames(ctx context.Context, id common.ChatID, games []competition.GameCode) error {
	if err := w.ChatRepository.SetEnabledGames(ctx, id, games); err != nil {
		return err
	}
	return w.failure
}

func (w *approvalWrites) UnsubscribeIfCurrent(ctx context.Context, id common.ChatID, event common.EventID, requestedAt time.Time) (bool, error) {
	if w.beforeRemoval != nil {
		w.beforeRemoval()
	}
	removed, err := w.SubscriptionRepository.UnsubscribeIfCurrent(ctx, id, event, requestedAt)
	if err != nil {
		return false, err
	}
	return removed, w.failure
}

func TestApprovalCommitsExactlyOneDecision(t *testing.T) {
	for _, kind := range []chat.ApprovalKind{chat.ApprovalUnsubscribe, chat.ApprovalDisableGame} {
		t.Run(string(kind), func(t *testing.T) { exerciseApproval(t, kind, false, false) })
		t.Run(string(kind)+"-competing", func(t *testing.T) { exerciseApproval(t, kind, true, false) })
	}
}

func TestApprovalPreservesConcurrentResubscription(t *testing.T) {
	exerciseApproval(t, chat.ApprovalUnsubscribe, false, true)
}

func exerciseApproval(t *testing.T, kind chat.ApprovalKind, competing, renew bool) {
	pool, ctx := newTestPool(t)
	id, user := common.ChatID{Value: -77}, common.UserID{Value: 1}
	chats := pg.NewChatRepository(pool)
	writes := &approvalWrites{ChatRepository: chats, SubscriptionRepository: pg.NewSubscriptionRepository(pool)}
	catalog := pg.NewCompetitionRepository(pool)
	pending, outbox := pg.NewPendingApprovalRepository(pool), pg.NewOutbox(pool)
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Title: "Group", Active: true, Locale: common.LocaleEN, Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2, competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetAutoSubscribeGame(ctx, id, competition.GameDota2, true); err != nil {
		t.Fatal(err)
	}
	event, err := catalog.SaveEvent(ctx, competition.Event{ID: common.NewEventID(), Name: "Event", Game: competition.GameCS2, ExternalID: "approval", Status: competition.EventUpcoming, Provider: "PANDASCORE"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writes.Subscribe(ctx, subscription.EventSubscription{ChatID: id, EventID: event.ID, SubscribedAt: time.Now().UTC(), Active: true}); err != nil {
		t.Fatal(err)
	}
	for i, grant := range []chat.Permission{kind.Permission(), chat.PermissionViewStats} {
		recipient := common.UserID{Value: int64(i + 2)}
		if err := chats.SetDMReachable(ctx, recipient, true); err != nil {
			t.Fatal(err)
		}
		if err := chats.AddModerator(ctx, chat.Moderator{ChatID: id, UserID: recipient, AppointedBy: user, DisplayName: "Member", Permissions: []chat.Permission{grant}}); err != nil {
			t.Fatal(err)
		}
	}
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	var announcements, notices atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ChatID int64 `json:"chat_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		switch body.ChatID {
		case id.Value:
			announcements.Add(1)
		case user.Value:
			notices.Add(1)
		default:
			t.Error("notification to an unexpected recipient")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer server.Close()
	h := &telegram.UpdateHandler{
		Chats: writes, Subscriptions: writes, Catalog: catalog, PendingApprovals: pending, Outbox: outbox,
		Authorization: chat.NewAuthorizationService(writes, invitationRoles{}), Clock: common.SystemUTCClock(), Texts: texts,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Client: telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "test"}, server.Client()),
	}
	action := "cfg:games:off:CS2"
	if kind == chat.ApprovalUnsubscribe {
		action = "unsubscribe:" + event.ID.Value.String()
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := h.Menu(ctx, user, common.LocaleEN, common.MenuAction{ChatID: &id.Value, Callback: action})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	jobs, err := outbox.Pending(ctx, 20)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected a single eligible DM, got %d: %v", len(jobs), err)
	}
	var delivery common.UnsubscribeConfirmationNotification
	if err := json.Unmarshal([]byte(jobs[0].Payload), &delivery); err != nil || delivery.UserID != 2 || delivery.Kind != string(kind) {
		t.Fatal("incorrect recipient or action")
	}
	token, err := common.ParseRequestID(delivery.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	check := func(resolved, approved bool) {
		t.Helper()
		p, err := pending.Find(ctx, token)
		if err != nil || (p == nil) != resolved {
			t.Fatal("resolution diverged from action")
		}
		group, err := chats.Find(ctx, id)
		if err != nil || group == nil || !group.AutoSubscribesTo(competition.GameDota2) || group.GameEnabled(competition.GameCS2) == (approved && kind == chat.ApprovalDisableGame) {
			t.Fatal("incorrect game set")
		}
		subs, err := writes.Subscriptions(ctx, id)
		if err != nil || (len(subs) == 0) != (approved && kind == chat.ApprovalUnsubscribe) {
			t.Fatal("incorrect subscription set")
		}
		want := int32(0)
		if resolved {
			want = 1
		}
		if notices.Load() != want || announcements.Load() > 1 || (announcements.Load() == 1) != approved {
			t.Fatalf("unexpected notifications %d/%d", notices.Load(), announcements.Load())
		}
	}
	check(false, false)
	decide := func(user int64, action string) error {
		_, err := h.Menu(ctx, common.UserID{Value: user}, common.LocaleEN, common.MenuAction{Callback: action + token.String()})
		return err
	}
	if err := decide(3, "unsubok:"); err != nil && !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal(err)
	}
	check(false, false)
	writes.failure = errors.New("simulated failure after mutation")
	if err := decide(2, "unsubok:"); !errors.Is(err, writes.failure) {
		t.Fatalf("expected injected failure, got %T", err)
	}
	check(false, false)
	writes.failure = nil
	if renew {
		// Commit a different subscription after validation, just before the write.
		writes.beforeRemoval = func() {
			if _, err := pool.Exec(ctx, "UPDATE event_subscription SET subscribed_at=clock_timestamp()+interval '1 second',origin='AUTO' WHERE chat_id=$1 AND event_id=$2", id.Value, event.ID.Value); err != nil {
				t.Fatal(err)
			}
		}
		if err := decide(2, "unsubok:"); err != nil {
			t.Fatal(err)
		}
		state, err := writes.Subscriptions(ctx, id)
		if err != nil || len(state) != 1 || state[0].Origin != "AUTO" || notices.Load() != 0 || announcements.Load() != 0 {
			t.Fatal("stale decision removed a renewed subscription or sent a false confirmation")
		}
		if stale, err := pending.Find(ctx, token); err != nil || stale != nil {
			t.Fatal("stale decision was left open")
		}
		return
	}
	for i := range 8 {
		wg.Go(func() {
			action := "unsubok:"
			if competing && i%2 == 0 {
				action = "unsubreject:"
			}
			if err := decide(2, action); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := decide(1, "unsubreject:"); err != nil {
		t.Fatal(err)
	}
	check(true, !competing || announcements.Load() == 1)
}
