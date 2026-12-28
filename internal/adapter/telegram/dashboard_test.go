package telegram

import (
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDashboardTopFiveAndPrivatePosition(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	h := UpdateHandler{Texts: texts}
	board := []scoring.UserStanding{}
	for i, name := range []string{"First", "Second", "Third", "Fourth", "Fifth", "Sixth", "Seventh"} {
		board = append(board, scoring.UserStanding{Rank: i + 1, UserID: common.UserID{Value: int64(i + 1)}, DisplayName: name, Predictions: 1})
	}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		for _, odds := range []bool{false, true} {
			for _, viewer := range []int64{0, 3, 7} {
				body := h.dashboardBoard(chat.Settings{Title: "A & B", Locale: locale}, board, common.UserID{Value: viewer}, odds)
				if !strings.Contains(body, "A &amp; B") || strings.Count(body, "Third") != 1 || !strings.Contains(body, "Fifth") || strings.Contains(body, "Sixth") || strings.Contains(body, "Seventh") != (viewer == 7) {
					t.Fatal("incorrect top five or viewer position")
				}
			}
		}
	}
}

func managementTap(cb *CallbackQuery) *CallbackQuery {
	if cb.Message.Chat.Type == "private" {
		return cb
	}
	tap := *cb
	message := *cb.Message
	data := chatScope(common.ChatID{Value: message.Chat.ID}).prefix() + *cb.Data
	message.Chat = Chat{ID: cb.From.ID, Type: "private"}
	tap.Message = &message
	tap.Data = &data
	return &tap
}

func TestManagementButtonsRejectedInGroup(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	id := common.ChatID{Value: -1}
	chats.settings[-1] = chat.Settings{ChatID: id, Locale: common.LocaleRU, Active: true}
	for _, data := range []string{"cfg:locale:EN", "cfg:root", "ask:pick:0", "access:add", "admin:events"} {
		*calls = nil
		if err := h.handleCallback(t.Context(), &CallbackQuery{ID: "test", From: User{ID: 1}, Message: &Message{Chat: Chat{ID: -1, Type: "group"}}, Data: &data}); err != nil {
			t.Fatal(err)
		}
		if privateCallbackAlert(t, *calls) != ru(t, "dashboard.private_admin") || chats.settings[-1].Locale != common.LocaleRU {
			t.Fatal("management exposed in group")
		}
	}
}

func managementNotice(t *testing.T, calls []map[string]any) string {
	t.Helper()
	var body string
	for _, c := range calls {
		if dest, ok := c["chat_id"].(float64); ok {
			if dest <= 0 {
				t.Fatal("management notice sent to group")
			}
			body = recordedText(c)
		}
	}
	return body
}

func TestProfileKeepsOriginAndPeriod(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	id := common.ChatID{Value: -1000000000883}
	roles := membershipByGroup{id: chat.RoleMember}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Title: "Scoped"}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	h.Scoring = &personalDataScoring{dataScoring: &dataScoring{}, months: []scoring.StatsMonth{{Year: 2026, Month: time.March}}, chats: []scoring.UserChatStanding{
		{ChatID: common.ChatID{Value: -22}, ChatTitle: "Unrelated", Points: 1799, Predictions: 9},
		{ChatID: id, ChatTitle: "Scoped", Points: 8, Predictions: 4},
	}}
	prefix := callbackScope{origin: id.Value}.prefix()
	tap := func(data string, want ...string) {
		t.Helper()
		*calls = nil
		if err := h.handleCallback(t.Context(), notifyCallback(data)); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(lastKeyboardCall(t, *calls)["reply_markup"])
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range want {
			if !strings.Contains(string(raw), "\""+key+"\"") {
				t.Fatalf("missing %s after %s: %s", key, data, raw)
			}
		}
	}
	tap(dashboardRoute("profile", id), prefix+"me:here", prefix+betsFilterCallback("", &id, "", 0), prefix+insightsFilterCallback("", &id))
	tap(prefix+"me:here", dashboardRoute("profile", id), prefix+"me:results")
	if text := lastText(*calls); !strings.Contains(text, "Scoped") || strings.Contains(text, "Unrelated") || strings.Contains(text, "1799") {
		t.Fatal("group totals mixed")
	}
	tap(prefix+"me:results", prefix+"me:here", prefix+"me:recentmonth:2026-03")
	tap(prefix+"me:recentmonth:2026-03", prefix+"me:results")
	tap(prefix+"me:month:2026-03", prefix+"me:months:2026")
	tap(prefix+"me:year:2026", prefix+"me:years")
	tap(dashboardRoute("settings", id), prefix+"me:locale:en", dashboardRoute("home", id))
	for range 2 {
		tap(prefix+"me:locale:en", prefix+"me:locale:ru", dashboardRoute("home", id))
	}
	tap(prefix+"prefs:home", dashboardRoute("settings", id))
	delete(roles, id)
	*calls = nil
	if err := h.handleCallback(t.Context(), notifyCallback(prefix+"me:here")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(lastText(*calls), "Scoped") {
		t.Fatal("revoked group still visible")
	}
}

func TestPrivateDashboardReturns(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := statsSettings(competition.GameCS2, competition.GameDota2)
	s.Active = true
	id := s.ChatID
	roles := membershipByGroup{id: chat.RoleAdministrator}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	h.Scoring = &playerDayFake{}
	prefix := chatScope(id).prefix()
	tap := func(data, want string) {
		t.Helper()
		*calls = nil
		if err := h.handleCallback(t.Context(), notifyCallback(data)); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(lastKeyboardCall(t, *calls)["reply_markup"])
		if err != nil || !strings.Contains(string(raw), "\""+want+"\"") {
			t.Fatalf("%s missing after %s: %s", want, data, raw)
		}
	}
	for _, locale := range []common.LocaleCode{common.LocaleEN, common.LocaleRU} {
		if err := chats.SetUserLocale(t.Context(), common.UserID{Value: 42}, locale); err != nil {
			t.Fatal(err)
		}
		s.Locale = common.LocaleRU
		if locale == common.LocaleRU {
			s.Locale = common.LocaleEN
		}
		chats.settings[id.Value] = s
		home := prefix + dashboardRoute("home", id)
		matches := dashboardRoute("matches", id)
		roles[id] = chat.RoleAdministrator
		tap(matches, home)
		tap(prefix+"g:matches:c", prefix+"g:matches")
		if !strings.Contains(lastText(*calls), h.Texts.Get("upcoming.title", locale)) {
			t.Fatal("lost personal language")
		}
		tap(prefix+"g:matches", home)
		tap(home, matches)
		tap(dashboardRoute("rank", id), prefix+"g:stats")
		roles[id] = chat.RoleMember
		tap(prefix+"g:stats", prefix+"g:rank")
		tap(prefix+"g:rank", home)
		tap(home, matches)
		tap(prefix+"g:home", matches)
	}
}

func TestGroupDashboardShowsKnownQualifierParticipants(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	id := common.ChatID{Value: -1}
	at := h.Clock.Now().Add(time.Hour)
	h.Catalog = &dataCatalog{unstartedMatches: map[common.EventID][]competition.Match{
		common.NewEventID(): {
			{ScheduledAt: &at},
			{ScheduledAt: &at, FirstTeam: &competition.Team{Name: "A & B"}},
			{ScheduledAt: &at, SecondTeam: &competition.Team{Name: "<C>"}},
			{ScheduledAt: &at, FirstTeam: &competition.Team{Name: "Third"}},
		},
	}}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		*calls = nil
		s := chat.Settings{ChatID: id, Locale: locale, EnabledGames: []competition.GameCode{competition.GameCS2}}
		if err := h.groupDashboard(t.Context(), replyTarget{chatID: id}, s); err != nil {
			t.Fatal(err)
		}
		body := lastText(*calls)
		if !strings.Contains(body, "A &amp; B — TBD") || !strings.Contains(body, "TBD — &lt;C&gt;") || strings.Contains(body, "Third") || strings.Count(body, "\n") != 2 {
			t.Fatalf("incorrect group preview: %q", body)
		}
	}
}
