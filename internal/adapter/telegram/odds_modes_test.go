package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

type oddsModesStore struct {
	contests  []prediction.Poll
	selected  common.ChatID
	policy    prediction.OddsPolicy
	poll      *prediction.Poll
	notice    *int64
	votes     int
	chosen    int
	savedName string
	at        time.Time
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
	s.at = v.VotedAt
	s.votes++
	s.chosen = v.OptionIndex
	s.savedName = v.DisplayName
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
	if err := publisher.Publish(context.Background(), event); err != nil || len(*calls) != 0 {
		t.Fatalf("missing odds notice default: calls=%v err=%v", *calls, err)
	}
	if err := chats.SetNotifyEnabled(context.Background(), common.ScopeChat, store.poll.ChatID.Value, string(common.ChatOddsMissing), true); err != nil {
		t.Fatal(err)
	}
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
func TestInformationalOddsRequireChatOptIn(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	ctx := context.Background()
	chatID := common.ChatID{Value: -1001234567890}
	messageID := int64(42)
	poll := prediction.Poll{
		ID: common.NewPollID(), ChatID: chatID, OddsMode: prediction.OddsInfo,
		Odds:   &prediction.OddsSnapshot{Prices: map[string]int{"2:0": 250}},
		Status: prediction.PollOpen, ClosesAt: h.Clock.Now().Add(time.Hour), TelegramMessageID: &messageID,
	}
	store := &oddsModesStore{poll: &poll}
	publisher := &OddsNoticePublisher{Client: h.Client, Chats: chats, Polls: store, Store: store, Texts: h.Texts, Clock: h.Clock}
	gateway := NewPollGateway(h.Client, nil, chats, h.Texts, h.Log, PollEnrichmentSources{})
	disclosure := func() bool {
		prefs, err := gateway.pollPreferences(ctx, poll.ChatID)
		if err != nil {
			t.Fatal(err)
		}
		return showOddsDisclosure(poll, prefs)
	}
	raw, err := json.Marshal(prediction.OddsNotice{PollID: poll.ID.Value.String(), ChatID: chatID.Value})
	if err != nil {
		t.Fatal(err)
	}
	event := common.OutboxMessage{Payload: string(raw)}
	if err := publisher.Publish(ctx, event); err != nil || len(*calls) != 0 || disclosure() {
		t.Fatalf("unexpected informational odds by default: calls=%v err=%v", *calls, err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatOddsInfo), true); err != nil {
		t.Fatal(err)
	}
	if err := publisher.Publish(ctx, event); err != nil || len(*calls) != 1 || !disclosure() {
		t.Fatalf("missing opted-in informational odds: calls=%v err=%v", *calls, err)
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
	cb.receivedAt = time.Now().Add(-time.Minute)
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
	if _, err := h.oddsContest(context.Background(), cb, replyTarget{}, settings, data); err != nil || store.votes != 1 || !store.at.Equal(cb.receivedAt) {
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

func (s *oddsModesStore) ActiveOddsContests(_ context.Context, id common.ChatID) ([]prediction.Poll, error) {
	s.selected = id
	return s.contests, nil
}

func (s *oddsModesStore) ActiveOddsContestsAll(context.Context) ([]prediction.Poll, error) {
	if s.poll == nil {
		return nil, nil
	}
	return []prediction.Poll{*s.poll}, nil
}
func TestMiniAppMemberCanChooseIndependentPredictionWithoutNativeVote(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	ctx := context.Background()
	group := common.ChatID{Value: -100}
	actor := common.UserID{Value: 42}
	now := time.Now()
	start := now.Add(2 * time.Hour)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 1)
	event := common.NewEventID()
	m := competition.Match{ID: common.NewMatchID(), EventID: event, Status: competition.MatchNotStarted, ScheduledAt: &start, Format: format, FirstTeam: &competition.Team{ID: common.NewTeamID(), Name: "First"}, SecondTeam: &competition.Team{ID: common.NewTeamID(), Name: "Second"}}
	h.Catalog = &dataCatalog{unstartedMatches: map[common.EventID][]competition.Match{event: {m}}}
	chats.settings[group.Value] = chat.Settings{ChatID: group, Active: true, Locale: common.LocaleRU, Timezone: "UTC", Title: "Group"}
	p := prediction.Poll{ID: common.NewPollID(), ChatID: group, MatchID: m.ID, FirstTeamID: m.FirstTeam.ID, SecondTeamID: m.SecondTeam.ID, OddsMode: prediction.OddsSeparate, Odds: &prediction.OddsSnapshot{FixtureID: "f", Bookmaker: "b", FormatKind: format.Kind, FormatSize: 1, Prices: map[string]int{"1:0": 200, "0:1": 300}}, Status: prediction.PollOpen, ClosesAt: start, Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 1}}, {Index: 1, Score: competition.MatchScore{Second: 1}}}}
	store := &oddsModesStore{poll: &p}
	h.Odds = store
	view, err := h.Menu(ctx, actor, common.LocaleRU, common.MenuAction{Callback: "lines:0:0", ActorName: "Verified Member"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(view)
	if !strings.Contains(string(raw), "First") {
		t.Fatalf("member contest missing: %s", raw)
	}
	scoped := chatScope(group).prefix()
	other := p
	other.ChatID = common.ChatID{Value: -200}
	other.ID = common.NewPollID()
	store.contests = []prediction.Poll{other}
	for range 32 {
		copyPoll := p
		copyPoll.ID = common.NewPollID()
		store.contests = append(store.contests, copyPoll)
	}
	store.contests = append(store.contests, p)
	check := func(action string) string {
		t.Helper()
		v, e := h.Menu(ctx, actor, common.LocaleRU, common.MenuAction{Callback: action})
		if e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	first := check(contestRoute(group, 0))
	if store.selected != group || !strings.Contains(first, dashboardRoute("profile", group)) || strings.Count(first, "odds:play:") != 8 || strings.Contains(first, chatScope(other.ChatID).prefix()) {
		t.Fatal("mixed contest groups")
	}
	last := check(contestRoute(group, 4))
	open := scoped + "odds:play:" + strings.ReplaceAll(p.ID.Value.String(), "-", "") + ":p4"
	if !strings.Contains(last, open) || strings.Count(last, "odds:play:") != 1 || !strings.Contains(last, contestRoute(group, 3)) {
		t.Fatal("missing last page")
	}
	if !strings.Contains(check(open), contestRoute(group, 4)) {
		t.Fatal("contest detail lost page")
	}
	view, err = h.Menu(ctx, actor, common.LocaleRU, common.MenuAction{Callback: scoped + "odds:play:" + p.ID.Value.String(), ActorName: "Verified Member"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(view)
	if !strings.Contains(string(raw), "First") || !strings.Contains(string(raw), "Second") {
		t.Fatalf("contest identity missing: %s", raw)
	}
	action := common.MenuAction{Callback: scoped + "odds:vote:" + p.ID.Value.String() + ":1", ActorName: "Verified Member"}
	if _, err := h.Menu(ctx, actor, common.LocaleRU, action); err != nil {
		t.Fatal(err)
	}
	if store.votes != 1 || store.chosen != 1 || store.savedName != "Verified Member" {
		t.Fatalf("vote=%+v", store)
	}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleLeft})
	_, _ = h.Menu(ctx, actor, common.LocaleRU, action)
	if store.votes != 1 {
		t.Fatal("revoked member voted")
	}
	if len(*calls) != 0 {
		t.Fatalf("Mini App leaked screens into Telegram: %v", *calls)
	}
}

func TestOddsDetailsShowVirtualReturn(t *testing.T) {
	rows := []scoring.UserStanding{{DisplayName: "A<B", Rank: 1, Points: 3200, Predictions: 1, ExactPredictions: 1}, {DisplayName: "unpriced"}}
	got := oddsDetails(rows, common.LocaleRU)
	if got != "1. A&lt;B · 1/1\n<b>+3,20</b> · ROI +320,0%" {
		t.Fatal(got)
	}
}

func TestDashboardOddsPreviewAndApply(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	store := &oddsModesStore{policy: prediction.DefaultOddsPolicy()}
	h.Odds = store
	id := common.ChatID{Value: -1000000001234}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU, Title: "Test"}
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	actor := common.UserID{Value: 42}
	open := func(data string) common.MenuView {
		t.Helper()
		v, err := h.Menu(t.Context(), actor, common.LocaleRU, common.MenuAction{ChatID: &id.Value, Callback: data})
		if err != nil || len(v.Messages) == 0 {
			t.Fatalf("missing view %v", err)
		}
		return v
	}
	selectButton := func(view common.MenuView, prefix string) string {
		t.Helper()
		key := findMenuButton(t, view, prefix)
		if !strings.HasPrefix(key, chatScope(id).prefix()) || len(key) > callbackDataLimit {
			t.Fatalf("missing scoped action %s", prefix)
		}
		return key
	}
	root := open("cfg:odds")
	enable := selectButton(root, "cfg:odds:enable:on")
	open(enable)
	root = open(enable)
	if !store.policy.Enabled {
		t.Fatal("repeat click disabled odds")
	}
	for _, pair := range [][2]string{{"mode", "INSTANT"}, {"ranking", "STANDARD"}} {
		before := store.policy
		pick := open(selectButton(root, "cfg:odds:pick:"+pair[0]))
		review := open(selectButton(pick, "cfg:odds:review:"+pair[0]+":"+pair[1]))
		if store.policy != before {
			t.Fatal("preview mutated settings")
		}
		apply := selectButton(review, "cfg:odds:policy:"+pair[0]+":"+pair[1])
		root = open(apply)
	}
	if store.policy.Mode != prediction.OddsInstant || store.policy.ShowOdds() || !store.policy.Enabled || len(*calls) != 0 {
		t.Fatal("selectors must change independently without sending messages")
	}
}
