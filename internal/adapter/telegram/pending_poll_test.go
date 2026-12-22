package telegram

import (
	"context"
	"strings"
	"testing"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

type pollDashboardStub struct {
	fakeScoring
	poll scoring.PendingPoll
}

func (s pollDashboardStub) NextPendingPoll(context.Context, common.UserID, time.Time) (*scoring.PendingPoll, error) {
	return &s.poll, nil
}

func TestPendingPollChecksMembershipAndDeadline(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	now := h.Clock.Now()
	topic := int64(17)
	user := common.UserID{Value: 100}
	poll := scoring.PendingPoll{ChatID: common.ChatID{Value: -1001234567890}, MessageID: 42, TopicID: &topic, First: "A&B", Second: "C", ChatTitle: "<league>", ClosesAt: now.Add(time.Hour)}
	h.Scoring = pollDashboardStub{poll: poll}
	text, url := h.pendingPollLink(context.Background(), user, common.LocaleRU)
	if !strings.Contains(text, "A&amp;B") || !strings.Contains(text, "&lt;league&gt;") || url != "https://t.me/c/1234567890/17/42" {
		t.Fatalf("text=%q url=%q", text, url)
	}
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleLeft})
	if text, url := h.pendingPollLink(context.Background(), user, common.LocaleEN); text != "" || url != "" {
		t.Fatal("left chat exposed")
	}
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleMember})
	h.Clock = common.FixedClock(poll.ClosesAt)
	if text, url := h.pendingPollLink(context.Background(), user, common.LocaleEN); text != "" || url != "" {
		t.Fatal("closed poll exposed")
	}
}
