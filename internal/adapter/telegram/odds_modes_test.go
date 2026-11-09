package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

type oddsModesStore struct {
	policy prediction.OddsPolicy
	poll   *prediction.Poll
	notice *int64
	votes  int
	chosen int
}

func (s *oddsModesStore) OddsEnabled(context.Context, common.ChatID) (bool, error) {
	return s.policy.Enabled, nil
}
func (s *oddsModesStore) SetOddsEnabled(_ context.Context, _ common.ChatID, on bool) error {
	s.policy.Enabled = on
	return nil
}
func (s *oddsModesStore) FreezeOddsMode(context.Context, common.ChatID, common.EventID) (bool, error) {
	return s.policy.Enabled, nil
}
func (s *oddsModesStore) OddsPolicy(context.Context, common.ChatID) (prediction.OddsPolicy, error) {
	return s.policy, nil
}
func (s *oddsModesStore) SetOddsPolicy(_ context.Context, _ common.ChatID, p prediction.OddsPolicy) error {
	s.policy = p
	return nil
}
func (s *oddsModesStore) OddsLeaderboard(context.Context, common.ChatID, common.EventID) ([]scoring.UserStanding, error) {
	return nil, nil
}
func (s *oddsModesStore) FindPoll(context.Context, common.PollID) (*prediction.Poll, error) {
	return s.poll, nil
}
func (s *oddsModesStore) SaveOddsVote(_ context.Context, _ common.ChatID, v prediction.Vote) error {
	s.votes++
	s.chosen = v.OptionIndex
	return nil
}
func (s *oddsModesStore) OddsNoticeState(context.Context, common.PollID) (string, *int64, error) {
	return "READY", s.notice, nil
}
func (s *oddsModesStore) MarkOddsNotice(_ context.Context, _ common.PollID, id int64) error {
	s.notice = &id
	return nil
}
func TestOddsNoticeIsOneCompanionWithoutReply(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	now := time.Date(2026, time.November, 9, 12, 0, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	from, to := 0, 23*60+59
	chats.settings[-1001234567890] = chat.Settings{ChatID: common.ChatID{Value: -1001234567890}, Active: true, Locale: common.LocaleRU, Timezone: "UTC", QuietFromMinute: &from, QuietToMinute: &to}
	messageID := int64(42)
	id := common.NewPollID()
	store := &oddsModesStore{poll: &prediction.Poll{ID: id, ChatID: common.ChatID{Value: -1001234567890}, OddsMode: prediction.OddsInfo, Status: prediction.PollOpen, ClosesAt: now.Add(time.Hour), TelegramMessageID: &messageID}}
	publisher := &OddsNoticePublisher{Client: h.Client, Chats: chats, Polls: store, Store: store, Texts: h.Texts, Clock: h.Clock}
	raw, _ := json.Marshal(prediction.OddsNotice{PollID: id.Value.String(), ChatID: -1001234567890})
	event := common.OutboxMessage{Payload: string(raw)}
	for range 2 {
		if err := publisher.Publish(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}
	if len(*calls) != 1 || (*calls)[0]["__method"] != "sendMessage" {
		t.Fatalf("calls %v", *calls)
	}
	if (*calls)[0]["disable_notification"] != true {
		t.Fatal("odds notice ignored quiet hours")
	}
	if _, exists := (*calls)[0]["reply_parameters"]; exists {
		t.Fatal("odds notice unexpectedly replied to poll")
	}
}
func TestIndependentOddsVoteChecksMembershipAndChat(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	id := common.NewPollID()
	store := &oddsModesStore{poll: &prediction.Poll{ID: id, ChatID: common.ChatID{Value: -100}, OddsMode: prediction.OddsSeparate, Odds: &prediction.OddsSnapshot{Prices: map[string]int{"2:0": 250}}, Status: prediction.PollOpen, ClosesAt: time.Now().Add(time.Hour), Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2}}}}}
	h.Odds = store
	cb := &CallbackQuery{ID: "cb", From: User{ID: 42, FirstName: "Player"}}
	settings := chat.Settings{ChatID: common.ChatID{Value: -100}, Locale: common.LocaleRU}
	data := "odds:vote:" + id.Value.String() + ":0"
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleLeft})
	if _, err := h.oddsContest(context.Background(), cb, replyTarget{}, settings, data); !errors.Is(err, chat.ErrAccessDenied) || store.votes != 0 {
		t.Fatalf("nonmember vote: %v", err)
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleMember})
	other := settings
	other.ChatID.Value = -200
	if _, err := h.oddsContest(context.Background(), cb, replyTarget{}, other, data); err != nil || store.votes != 0 {
		t.Fatalf("cross-chat vote: %v", err)
	}
	if _, err := h.oddsContest(context.Background(), cb, replyTarget{}, settings, data); err != nil || store.votes != 1 {
		t.Fatalf("own vote: %v count=%d", err, store.votes)
	}
}

type oddsRankChats struct {
	*fakeChats
	policy prediction.OddsPolicy
}

func (s oddsRankChats) OddsPolicy(context.Context, common.ChatID) (prediction.OddsPolicy, error) {
	return s.policy, nil
}
func (s oddsRankChats) SetOddsPolicy(context.Context, common.ChatID, prediction.OddsPolicy) error {
	return nil
}
func (s oddsRankChats) OddsLeaderboardPeriod(context.Context, common.ChatID, scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	return []scoring.UserStanding{{DisplayName: "OddsOnly", Rank: 1, Points: 1500, Predictions: 1, ExactPredictions: 1}}, nil
}
func TestMatchResultHonorsRankingSelection(t *testing.T) {
	for _, ranking := range []string{"BOTH", "STANDARD", "ODDS"} {
		t.Run(ranking, func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, chats := newTestHandler(t, server)
			policy := prediction.DefaultOddsPolicy()
			if ranking != "BOTH" {
				policy.Rankings = "SINGLE"
				policy.Primary = ranking
			}
			publisher := NewMatchResultPublisher(h.Client, oddsRankChats{chats, policy}, h.Texts, "")
			n := common.MatchResultNotification{ChatID: -100, EventID: uuid.NewString(), FirstTeam: "A", SecondTeam: "B", Score: "2:0", Standings: []common.StandingNotification{{DisplayName: "StandardOnly", Rank: 1, Points: 3}}}
			raw, _ := json.Marshal(n)
			if err := publisher.Publish(context.Background(), common.OutboxMessage{ID: uuid.New(), Payload: string(raw)}); err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal((*calls)[0])
			text := string(encoded)
			if strings.Contains(text, "StandardOnly") != policy.ShowStandard() || strings.Contains(text, "OddsOnly") != policy.ShowOdds() {
				t.Fatalf("ranking %s: %s", ranking, text)
			}
		})
	}
}
