package telegram

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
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
func (s *approvalChats) RequestMiniAppAccess(context.Context, common.UserID, time.Time) (bool, error) {
	if s.status != "" {
		return false, nil
	}
	s.status = chat.MiniAppPending
	s.requests++
	return true, nil
}
func (s *approvalChats) DecideMiniAppAccess(context.Context, common.UserID, chat.MiniAppStatus, common.UserID, time.Time) error {
	return nil
}
func (s *approvalChats) DecidePendingMiniAppAccess(context.Context, common.UserID, chat.MiniAppStatus, common.UserID, time.Time) (bool, error) {
	return true, nil
}
func (s *approvalChats) PendingMiniAppRequests(context.Context, *chat.MiniAppRequestCursor, int) ([]chat.MiniAppAccess, error) {
	return nil, nil
}

func TestMiniAppApprovalReviewAndApplyRootOnly(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	store := &approvalChats{fakeChats: chats, status: chat.MiniAppDenied}
	h.Chats = store
	h.TeamMatchOperatorChatIDs = []int64{1}
	ctx := context.Background()
	user := common.UserID{Value: 42}
	status := h.miniAppStatusFor(ctx, user)
	if status != chat.MiniAppGranted {
		t.Fatal("default approval must be off")
	}
	target := replyTarget{chatID: common.ChatID{Value: 1}}
	if err := h.systemSettingAction(ctx, target, user, common.LocaleRU, "ops:apply:approval:on"); err != nil {
		t.Fatal(err)
	}
	if store.writes != 0 {
		t.Fatal("non-root changed global access policy")
	}
	root := common.UserID{Value: 1}
	if err := h.systemSettingAction(ctx, target, root, common.LocaleRU, "ops:review:approval:on"); err != nil {
		t.Fatal(err)
	}
	if store.writes != 0 {
		t.Fatal("preview changed access")
	}
	for range 2 {
		if err := h.systemSettingAction(ctx, target, root, common.LocaleRU, "ops:apply:approval:on"); err != nil {
			t.Fatal(err)
		}
	}
	if store.writes != 1 {
		t.Fatal("duplicate policy write")
	}
	if store.policy != "true" {
		t.Fatal("approval not enabled")
	}
	status = h.miniAppStatusFor(ctx, user)
	if status != chat.MiniAppDenied {
		t.Fatal("stored decisions must apply when enabled")
	}
	if err := h.systemSettingAction(ctx, target, root, common.LocaleRU, "ops:apply:approval:off"); err != nil {
		t.Fatal(err)
	}
	status = h.miniAppStatusFor(ctx, user)
	if status != chat.MiniAppGranted || store.policy != "false" {
		t.Fatal("approval not disabled")
	}
}

type pagedApprovalChats struct {
	*approvalChats
	after   *chat.MiniAppRequestCursor
	decided common.UserID
}

func (s *pagedApprovalChats) PendingMiniAppRequests(_ context.Context, after *chat.MiniAppRequestCursor, _ int) ([]chat.MiniAppAccess, error) {
	s.after = after
	if s.decided.Value != 0 {
		return nil, nil
	}
	return []chat.MiniAppAccess{{UserID: common.UserID{Value: 42}}}, nil
}

func (s *pagedApprovalChats) DecidePendingMiniAppAccess(_ context.Context, user common.UserID, _ chat.MiniAppStatus, _ common.UserID, _ time.Time) (bool, error) {
	s.decided = user
	return true, nil
}

func TestMiniAppAccessQueueReturnsToOriginalPageAfterReview(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	store := &pagedApprovalChats{approvalChats: &approvalChats{fakeChats: chats, status: chat.MiniAppPending}}
	handler.Chats = store
	handler.TeamMatchOperatorChatIDs = []int64{1}

	open := func(callback string) []string {
		t.Helper()
		view, err := handler.Menu(t.Context(), common.UserID{Value: 1}, common.LocaleEN, common.MenuAction{Callback: callback})
		if err != nil {
			t.Fatal(err)
		}
		var actions []string
		for _, message := range view.Messages {
			var payload struct {
				Keyboard InlineKeyboard `json:"reply_markup"`
			}
			if err := json.Unmarshal(message, &payload); err != nil {
				t.Fatal(err)
			}
			for _, row := range payload.Keyboard.InlineKeyboard {
				for _, button := range row {
					if button.CallbackData != nil {
						actions = append(actions, *button.CallbackData)
					}
				}
			}
		}
		return actions
	}
	const cursor = "g8:9"
	page := adminAccessPagePrefix + cursor
	review := "ops:access:view:42:" + cursor
	grant := "ops:access:grant:42:" + cursor
	if got := open(page); !slices.Contains(got, review) {
		t.Fatalf("page actions = %v, missing %s", got, review)
	}
	if got := open(review); !slices.Contains(got, page) || !slices.Contains(got, grant) {
		t.Fatalf("review actions = %v, want return to page and grant", got)
	}
	open(grant)
	if store.decided.Value != 42 || store.after == nil || store.after.UserID.Value != 9 || store.after.RequestedAt.UnixMicro() != 584 {
		t.Fatalf("decided user = %v, resumed cursor = %+v", store.decided, store.after)
	}
}

func TestSystemSettingsReviewAndRecheckRights(t *testing.T) {
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		for _, name := range []string{"approval", "logos"} {
			server, calls := newRecordingServer(t)
			t.Cleanup(server.Close)
			h, chats := newTestHandler(t, server)
			store := &approvalChats{fakeChats: chats}
			h.Chats = store
			root := common.UserID{Value: 1}
			h.TeamMatchOperatorChatIDs = []int64{1}
			target := sendTarget(common.ChatID{Value: 1}, nil)
			for _, state := range []string{"on", "off"} {
				*calls = nil
				review := "ops:review:" + name + ":" + state
				apply := "ops:apply:" + name + ":" + state
				before := store.writes
				if err := h.systemSettingAction(t.Context(), target, root, locale, review); err != nil {
					t.Fatal(err)
				}
				cds, _ := findKeyboardButtons(*calls)
				if !slices.Contains(cds, apply) || !slices.Contains(cds, "ops:home") || store.writes != before || lastText(*calls) != h.Texts.Get("ops."+name+"."+state, locale) {
					t.Fatal("invalid review")
				}
				h.TeamMatchOperatorChatIDs = nil
				if err := h.systemSettingAction(t.Context(), target, root, locale, apply); err != nil || store.writes != before {
					t.Fatal("lost rights")
				}
				h.TeamMatchOperatorChatIDs = []int64{1}
				for range 2 {
					if err := h.systemSettingAction(t.Context(), target, root, locale, apply); err != nil {
						t.Fatal(err)
					}
				}
				if store.writes != before+1 {
					t.Fatal("duplicate setting write")
				}
			}
		}
	}
}

func TestMiniAppRequestKeepsGroupAndAnswersOnce(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	store := &approvalChats{fakeChats: chats, policy: "true"}
	h.Chats = store
	h.MiniAppURL = "https://example.org"
	h.TeamMatchOperatorChatIDs = []int64{1}
	out := &countingOutbox{}
	h.Outbox = out
	id := common.ChatID{Value: -1000000000883}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Title: "Scoped"}
	h.Authorization = chat.NewAuthorizationService(chats, membershipByGroup{id: chat.RoleMember})
	h.Scoring = &playerDayFake{}
	action := callbackScope{origin: id.Value}.prefix() + "me:app"
	for range 2 {
		*calls = nil
		if err := h.handleCallback(t.Context(), notifyCallback(action)); err != nil {
			t.Fatal(err)
		}
		answers := 0
		for _, c := range *calls {
			if c["__method"] == "answerCallbackQuery" {
				answers++
			}
		}
		buttons, _ := findKeyboardButtons(*calls)
		if answers != 1 || !slices.Contains(buttons, dashboardRoute("matches", id)) || slices.Contains(buttons, "me:app") {
			t.Fatalf("answers=%d or invalid pending dashboard", answers)
		}
	}
	if store.requests != 1 || out.count != 1 {
		t.Fatal("duplicate request or operator notification")
	}
}
