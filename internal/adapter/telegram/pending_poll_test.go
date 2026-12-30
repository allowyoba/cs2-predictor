package telegram

import (
	"context"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type pollDashboardStub struct {
	fakeScoring
	poll   scoring.PendingPoll
	others []scoring.PendingPoll
}

func (s pollDashboardStub) PendingPolls(context.Context, common.UserID, time.Time, int) ([]scoring.PendingPoll, error) {
	return append([]scoring.PendingPoll{s.poll}, s.others...), nil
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

type membershipByGroup map[common.ChatID]chat.MemberRole

func (m membershipByGroup) Role(_ context.Context, id common.ChatID, _ common.UserID) (chat.MemberRole, error) {
	return m[id], nil
}

func TestPendingPollFallsThroughInaccessibleGroup(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	first := scoring.PendingPoll{ChatID: common.ChatID{Value: -1001234567890}, MessageID: 6, First: "Hidden", ChatTitle: "Private", ClosesAt: h.Clock.Now().Add(time.Hour)}
	second := scoring.PendingPoll{ChatID: common.ChatID{Value: -1001234567891}, MessageID: 7, First: "Visible", ChatTitle: "League", ClosesAt: h.Clock.Now().Add(2 * time.Hour)}
	h.Scoring = pollDashboardStub{poll: first, others: []scoring.PendingPoll{second}}
	h.Authorization = chat.NewAuthorizationService(h.Chats, membershipByGroup{first.ChatID: chat.RoleKicked, second.ChatID: chat.RoleMember})
	text, link := h.pendingPollLink(context.Background(), common.UserID{Value: 100}, common.LocaleEN)
	if strings.Contains(text, "Private") || strings.Contains(text, "Hidden") || !strings.Contains(text, "Visible") || !strings.HasSuffix(link, "/7") {
		t.Fatal("did not select the next accessible chat")
	}
}
