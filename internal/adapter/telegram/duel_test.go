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

type fakeDuelStore struct {
	playerDayFake
	scoring.DuelRepository
	duel            scoring.Duel
	accepted, reads int
}

func (s *fakeDuelStore) DuelSeat(context.Context, common.RequestID, common.UserID, time.Time) (scoring.DuelSeat, error) {
	return s.duel.DuelSeat, nil
}
func (s *fakeDuelStore) Duel(context.Context, common.RequestID, common.UserID, time.Time) (scoring.Duel, error) {
	s.reads++
	return s.duel, nil
}
func (s *fakeDuelStore) AcceptDuel(_ context.Context, _ common.RequestID, user common.UserID, _ time.Time) error {
	s.duel.Guest = user
	s.accepted++
	return nil
}
func (s *fakeDuelStore) Duels(context.Context, common.ChatID, common.UserID, time.Time, int) ([]scoring.DuelSummary, error) {
	return []scoring.DuelSummary{s.duel.DuelSummary}, nil
}

func TestDuelPrivateLinkAndMembership(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.BotUsername = "example_bot"
	group, host, guest := common.ChatID{Value: -1000000001123}, common.UserID{Value: 42}, common.UserID{Value: 43}
	chats.settings[group.Value] = chat.Settings{ChatID: group, Title: "A & B", Active: true}
	roles := membershipByGroup{group: chat.RoleMember}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	// A real deadline like 22:13 contains the hidden score "2:1".
	now := time.Date(2026, 1, 1, 10, 30, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	token := common.NewRequestID()
	deadline := now.Add(time.Hour)
	store := &fakeDuelStore{duel: scoring.Duel{
		DuelSummary: scoring.DuelSummary{DuelSeat: scoring.DuelSeat{Chat: group, Host: host}, Scope: scoring.DuelPicks, ID: token, HostName: "A < B", Zone: "UTC", Expires: deadline},
		Matches:     []scoring.DuelMatch{{First: "Red", Second: "Blue", ClosesAt: deadline, Host: &competition.MatchScore{First: 2, Second: 1}}},
	}}
	store.groups = []common.ChatID{group}
	h.Scoring = store
	for _, tc := range []struct{ route, want string }{
		{duelHome(group, 3) + "!d7.0", playerCallback(group, 7)},
		{duelHome(group, 3) + "!p.0", dashboardRoute("profile", group)},
		{duelHome(group, 3) + "!d7.0", "vs:view:" + token.String() + "!d7.3"},
		{"vs:view:" + token.String() + "!d7.3", duelHome(group, 3) + "!d7.3"},
	} {
		v, e := h.Menu(t.Context(), host, common.LocaleEN, common.MenuAction{Callback: tc.route})
		if e != nil || len(v.Messages) != 1 || !strings.Contains(string(v.Messages[0]), tc.want) {
			t.Fatal("duel navigation", tc.route[:7])
		}
	}
	store.reads = 0
	open := func(user common.UserID, action string) string {
		t.Helper()
		err := h.duelScreen(t.Context(), sendTarget(common.ChatID(user), nil), user, common.LocaleEN, ternary(action == "view", "vs:", "duel:")+action+":"+token.String())
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal((*calls)[len(*calls)-1])
		return string(body)
	}
	if body := open(host, "view"); !strings.Contains(body, "copy_text") || !strings.Contains(body, "?start=duel_"+token.String()) || strings.Contains(body, "duel:accept") {
		t.Fatal("owner link")
	}
	if body := open(guest, "view"); !strings.Contains(body, "duel:accept") || strings.Contains(body, "copy_text") || strings.Contains(body, "2:1") || store.accepted != 0 {
		t.Fatal("preview exposed data or accepted")
	}
	roles[group] = chat.RoleLeft
	if body := open(guest, "accept"); strings.Contains(body, "Red") || store.accepted > 0 || store.reads != 2 {
		t.Fatal("former member used the link")
	}
	roles[group] = chat.RoleMember
	if body := open(guest, "accept"); !strings.Contains(body, "In progress") || strings.Contains(body, "2:1") || store.accepted != 1 {
		t.Fatal("invalid accepted screen")
	}
	if body := open(guest, "view"); strings.Contains(body, "11:30") || !strings.Contains(body, "Waiting for an update") || strings.Contains(body, "2:1") {
		t.Error("stale voting deadline or hidden prediction displayed")
	}
	message, topic := int64(42), int64(17)
	store.duel.Matches[0].MessageID, store.duel.Matches[0].TopicID = &message, &topic
	if body := open(guest, "view"); !strings.Contains(body, "11:30") || !strings.Contains(body, "/17/42") || strings.Contains(body, "2:1") {
		t.Error("missing valid poll link or hidden prediction displayed")
	}
	h.Clock = common.FixedClock(deadline)
	if body := open(guest, "view"); strings.Contains(body, "/17/42") || !strings.Contains(body, "Waiting for an update") {
		t.Error("link remained at the deadline")
	}
	store.duel.Matches[0].Closed = true
	if body := open(guest, "view"); !strings.Contains(body, "2:1") {
		t.Fatal("closed comparison missing")
	}
	if err := h.duelScreen(t.Context(), sendTarget(group, nil), guest, common.LocaleRU, "vs:home"); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("duel in group")
	}
}

func TestDuelButtonsFitAndToggle(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	const key = "-1y2p0ij32e8e8"
	d := duelPanel{UpdateHandler: h, locale: common.LocaleRU}
	options := make([]scoring.DuelOption, scoring.DuelPickLimit)
	for i := range options {
		options[i] = scoring.DuelOption{Poll: common.NewPollID(), EventID: common.NewEventID(), Event: "Tournament", ClosesAt: time.Now().Add(time.Duration(i+1) * time.Hour)}
	}
	fp := scoring.DuelFingerprint(options, time.UTC)
	for _, scope := range []scoring.DuelScope{scoring.DuelDay, scoring.DuelEvent, scoring.DuelPicks} {
		rows := d.choices(scope, options, time.UTC, 1, "vs:make:"+key+":"+string(scope)+":"+fp+":", "vs:picks:"+key+":"+fp+":")
		if len(rows) == 0 {
			t.Fatal("empty list")
		}
		for _, row := range rows {
			if len(*row[0].CallbackData+"!drs.7ps") > callbackDataLimit {
				t.Fatal("button too long")
			}
		}
		if scope == scoring.DuelPicks && (!strings.HasSuffix(*rows[0][0].CallbackData, ":0") || !strings.HasSuffix(*rows[1][0].CallbackData, ":3")) {
			t.Fatal("selection was lost")
		}
	}
}
