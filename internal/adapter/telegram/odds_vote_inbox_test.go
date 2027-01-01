package telegram

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type callbackInboxProbe struct {
	oddsModesStore
	queued, applied int
	fail            error
}

func (s *callbackInboxProbe) EnqueueOddsVote(_ context.Context, botID, updateID int64, token uuid.UUID, group common.ChatID, v prediction.Vote) error {
	if botID <= 0 || updateID <= 0 || token == uuid.Nil || group != s.poll.ChatID || v.PollID != s.poll.ID {
		return chat.ErrAccessDenied
	}
	s.queued++
	s.at = v.VotedAt
	return nil
}
func (s *callbackInboxProbe) ApplyOddsVote(context.Context, int64, int64) error {
	s.applied++
	return s.fail
}

func TestIndependentOddsCallbackReceipt(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.BotID = 1
	group := common.ChatID{Value: -100}
	chats.settings[group.Value] = chat.Settings{ChatID: group, Locale: common.LocaleEN, Active: true}
	now := time.Now().UTC()
	h.Clock = common.FixedClock(now)
	store := &callbackInboxProbe{fail: context.DeadlineExceeded}
	store.poll = &prediction.Poll{ID: common.NewPollID(), ChatID: group, OddsMode: prediction.OddsSeparate, Odds: &prediction.OddsSnapshot{Prices: map[string]int{"2:0": 245}}, Status: prediction.PollOpen, ClosesAt: now.Add(time.Minute), Options: []prediction.Option{{Score: competition.MatchScore{First: 2}}}}
	h.Odds = store
	data := "odds:vote:" + store.poll.ID.Value.String() + ":0"
	cb := &CallbackQuery{ID: "test", From: User{ID: 8, FirstName: "Test"}, Data: &data, Message: &Message{Chat: Chat{ID: group.Value, Type: "group"}}}
	u := Update{UpdateID: 1, CallbackQuery: cb}
	limiter := NewInboundLimiter(1, 1)
	h.InboundLimiter = limiter
	limiter.Allow(8)
	if err := h.Handle(context.Background(), u); err == nil || store.queued != 0 {
		t.Fatal("overloaded callback lost")
	}
	h.InboundLimiter = nil
	for range 2 {
		if err := h.Handle(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	if store.queued != 1 || store.applied != 1 || store.votes != 0 || !store.at.Equal(now) {
		t.Fatal("duplicate or unpersisted choice")
	}
	if len(*calls) != 1 || (*calls)[0]["text"] != h.Texts.Get("odds.vote_pending", common.LocaleEN) {
		t.Fatal("incorrect delivery feedback")
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleLeft})
	u.UpdateID++
	_ = h.Handle(context.Background(), u)
	if store.queued != 1 {
		t.Fatal("revoked member queued vote")
	}
	store.poll.Status = prediction.PollClosed
	store.poll.BotManagedDeadline = true
	leased := *cb
	leased.receivedAt = now
	leased.oddsLease = &oddsVoteLease{}
	if !contestActionAllowed(store.poll, group, now.Add(time.Hour), &leased) {
		t.Fatal("lost original receipt")
	}
	leased.receivedAt = store.poll.ClosesAt
	if contestActionAllowed(store.poll, group, now.Add(time.Hour), &leased) {
		t.Fatal("accepted at cutoff")
	}
}
