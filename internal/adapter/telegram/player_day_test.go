package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type playerDayFake struct {
	fakeScoring
	groups []common.ChatID
	data   scoring.PlayerDay
	reads  int
}

func (s *playerDayFake) PlayerGroups(context.Context, common.UserID, time.Time) ([]common.ChatID, error) {
	return s.groups, nil
}
func (s *playerDayFake) PlayerDay(_ context.Context, _ common.UserID, _ common.ChatID, _ time.Time, _ *time.Location, page int) (scoring.PlayerDay, error) {
	s.reads++
	if page > 0 {
		return scoring.PlayerDay{}, nil
	}
	return s.data, nil
}
func TestPrivateDayRechecksMembershipAndActions(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	now := time.Now()
	h.Clock = common.FixedClock(now)
	user := common.UserID{Value: 42}
	target := sendTarget(common.ChatID(user), nil)
	id, removed := common.ChatID{Value: -1000000001123}, common.ChatID{Value: -1000000001124}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Title: "A & B", Active: true}
	chats.settings[removed.Value] = chat.Settings{ChatID: removed, Title: "Other", Active: true}
	roles := membershipByGroup{id: chat.RoleMember, removed: chat.RoleLeft}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	reader := &playerDayFake{groups: []common.ChatID{removed, id}}
	h.Scoring = reader
	topic := int64(12)
	for i := range 4 {
		reader.data.Open = append(reader.data.Open, scoring.PendingPoll{ChatID: id, TopicID: &topic, MessageID: int64(15 + i), First: "Alpha", Second: "Beta", ClosesAt: now.Add(time.Hour)})
	}
	reader.data.Waiting = []scoring.ActivePrediction{{ChatID: id, FirstTeamName: "Waiting", PredictedScore: competition.MatchScore{First: 2}}}
	reader.data.Standing = scoring.UserStanding{Rank: 2, Points: 19, Predictions: 10, CorrectPredictions: 5}
	reader.data.Results = []scoring.DayResult{{First: "Closed", Second: "Result", Points: 3, Same: 2, Total: 4}}
	view, err := h.playerView(t.Context(), user, common.ChatID{}, 0, false)
	if err != nil || view == nil || view.group.ChatID != id || reader.reads != 1 {
		t.Fatal("did not skip departed chat")
	}
	text, rows := h.playerContent(view, common.LocaleEN, true)
	if strings.Contains(text, "Other") || !strings.Contains(text, "A &amp; B") || !strings.Contains(text, "2 of 4") || strings.Index(text, "Waiting") > strings.Index(text, "Closed") {
		t.Fatal("invalid day grouping or comparison")
	}
	raw, _ := json.Marshal(rows)
	if strings.Count(string(raw), "/12/") != 3 || !strings.Contains(string(raw), "More polls") || strings.Contains(string(raw), "/12/18") {
		t.Fatal("wrong number or topic of direct links")
	}
	view.Open = nil
	text, rows = h.playerContent(view, common.LocaleEN, true)
	raw, _ = json.Marshal(rows)
	if strings.Contains(string(raw), "t.me/") || strings.Contains(text, "Unanswered") {
		t.Fatal("voting prompt left after voting")
	}
	if err := h.playerCallback(t.Context(), target, user, common.LocaleEN, playerCallback(id, 1)); err != nil || reader.reads != 3 {
		t.Fatal("did not recover from stale pagination")
	}
	if err := h.openPlayerDay(t.Context(), sendTarget(id, nil), user, common.LocaleEN, id, 0, false); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("rendered private data in group")
	}
	outage := errors.New("temporarily unavailable")
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{err: outage})
	if _, err := h.playerView(t.Context(), user, common.ChatID{}, 0, false); !errors.Is(err, outage) || reader.reads != 3 {
		t.Fatal("outage treated as absence")
	}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	roles[id] = chat.RoleKicked
	if err := h.playerCallback(t.Context(), target, user, common.LocaleEN, playerCallback(id, 0)); err != nil || reader.reads != 3 {
		t.Fatal("kept reading after departure")
	}
	body, _ := json.Marshal((*calls)[len(*calls)-1])
	if strings.Contains(string(body), "Alpha") || strings.Contains(string(body), "Waiting") {
		t.Fatal("departed group details visible")
	}
}

func TestPlayerDayInitialAccessAndWrongScopes(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	actor := common.UserID{Value: 2}
	for _, data := range []string{"me:day:invalid", "me:day:4:0", "me:day:-1:-4", "me:day:-1:32000"} {
		if err := h.playerCallback(t.Context(), sendTarget(common.ChatID(actor), nil), actor, common.LocaleEN, data); err == nil {
			t.Fatal("invalid player callback")
		}
	}
}

func TestPlayerMajorityDescriptions(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	draw := scoring.Consensus(5, 3, 1, 1, competition.MatchScore{First: 1, Second: 1})
	if text := h.consensusLine(common.LocaleRU, draw, "First", "Second", 3, 5); !strings.Contains(text, "ничья") || !strings.Contains(text, "3/5") {
		t.Fatal("draw comparison")
	}
	split := scoring.Consensus(4, 1, 2, 2, competition.MatchScore{First: 2})
	if text := h.consensusLine(common.LocaleEN, split, "First", "Second", 1, 4); !strings.Contains(text, "No majority") {
		t.Fatal("split treated as a majority")
	}
	oppose := scoring.Consensus(5, 1, 1, 4, competition.MatchScore{First: 2})
	if text := h.consensusLine(common.LocaleEN, oppose, "First", "A & B", 1, 5); !strings.Contains(text, "Against the majority") || !strings.Contains(text, "&amp;") {
		t.Fatal("escaping or agreement")
	}
}

func TestPrivateDayShowsConsensusOnlyAfterClosure(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	h, _ := newTestHandler(t, srv)
	id := common.ChatID{Value: -1}
	v := &playerView{group: chat.Settings{ChatID: id}}
	for _, tc := range []struct{ closed, open, want bool }{{false, false, false}, {false, true, false}, {true, true, false}, {true, false, true}} {
		v.Waiting = []scoring.ActivePrediction{{ChatID: id, FirstTeamName: "Team", SecondTeamName: "Rival", TotalVotes: 4, SameChoice: 2, PollClosed: tc.closed, VotingOpen: tc.open}}
		text := strings.Join(h.dayWaiting(v, common.LocaleEN, true), "\n")
		if !strings.Contains(text, "Team") || strings.Contains(text, "2 of 4") != tc.want {
			t.Fatal("incorrect consensus visibility")
		}
	}
}

func TestSavedPredictionScheduleAndEditSafety(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	h, _ := newTestHandler(t, srv)
	now := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	start := now.Add(time.Hour)
	moved := start.Add(time.Hour)
	id := common.ChatID{Value: -1000000001123}
	msg := int64(61)
	v := &playerView{group: chat.Settings{ChatID: id, Title: "A"}, zone: time.FixedZone("MSK", 3*3600)}
	for _, locale := range []common.LocaleCode{common.LocaleEN, common.LocaleRU} {
		for _, tc := range []struct {
			state    string
			at       *time.Time
			label    string
			editable bool
		}{
			{"voting", &start, "06:00", true},
			{"moved", &moved, "07:00", false},
			{"unknown", nil, "day.time_unknown", false},
			{"started", &start, "upcoming.live", false},
			{"closed", &start, "06:00", false},
		} {
			item := scoring.ActivePrediction{ChatID: id, FirstTeamName: "Team", SecondTeamName: "Other", ScheduledAt: tc.at, ClosesAt: start, PollMessageID: &msg, VotingOpen: true, Status: competition.MatchNotStarted}
			switch tc.state {
			case "started":
				item.Live = true
			case "closed":
				item.PollClosed = true
				item.VotingOpen = false
			case "moved":
				item.Status = competition.MatchPostponed
			}
			v.Waiting = []scoring.ActivePrediction{item}
			for _, full := range []bool{false, true} {
				text, _ := h.playerContent(v, locale, full)
				label := tc.label
				if strings.Contains(label, ".") {
					label = h.Texts.Get(label, locale)
				}
				if !strings.Contains(text, label) || strings.Contains(text, "t.me/") != tc.editable || strings.Contains(text, h.Texts.Get("day.answered", locale)) != tc.editable {
					t.Fatalf("incorrect %s state for %s, full=%v: %s", tc.state, locale, full, text)
				}
				if tc.state == "moved" && (strings.Contains(text, "06:00") || !strings.Contains(text, h.Texts.Get("dashboard.postponed", locale))) {
					t.Fatal("obsolete schedule or missing reschedule notice")
				}
			}
		}
	}
}

type stateDayFake struct {
	playerDayFake
	ids  []common.PollID
	fail bool
}

func (s *stateDayFake) AIStates(_ context.Context, _ common.UserID, ids []common.PollID) (map[common.PollID]common.AIState, error) {
	s.ids = append(s.ids, ids...)
	if s.fail {
		return nil, errors.New("offline")
	}
	return map[common.PollID]common.AIState{ids[0]: {Status: "RETRY"}, ids[1]: {Status: "PAUSED"}}, nil
}

func TestPlayerDayPrivateAIStatus(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	reader := &stateDayFake{}
	h.Scoring = reader
	id := common.ChatID{Value: -1001}
	view := &playerView{group: chat.Settings{ChatID: id}, zone: time.UTC}
	for i := range 4 {
		item := scoring.ActivePrediction{ChatID: id, PollID: common.NewPollID(), FirstTeamName: "Team", PollClosed: i == 2}
		if i == 3 {
			item.ChatID.Value--
		}
		view.Waiting = append(view.Waiting, item)
	}
	h.loadPlayerAIStates(t.Context(), common.UserID{Value: 42}, view)
	if len(reader.ids) != 2 || reader.ids[0] != view.Waiting[0].PollID || reader.ids[1] != view.Waiting[1].PollID {
		t.Fatal("unscoped AI lookup")
	}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		text, _ := h.playerContent(view, locale, true)
		summary, _ := h.playerContent(view, locale, false)
		for _, key := range []string{"ui.ai_retry", "ui.ai_paused"} {
			label := h.Texts.Get(key, locale)
			if label == key || strings.Count(text, label) != 1 || strings.Contains(summary, label) {
				t.Fatal("invalid AI hint", key)
			}
		}
	}
	reader.fail = true
	view.aiStates = nil
	h.loadPlayerAIStates(t.Context(), common.UserID{Value: 42}, view)
	if text, _ := h.playerContent(view, common.LocaleEN, true); !strings.Contains(text, "Team") || len(view.aiStates) != 0 {
		t.Fatal("status outage broke predictions")
	}
}
