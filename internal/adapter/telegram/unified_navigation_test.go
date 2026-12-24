package telegram

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

func TestHomeShowsOneOpenMatchThenTheSavedPick(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	id := common.ChatID{Value: -1000000001123}
	topic, msg := int64(21), int64(61)
	other := common.ChatID{Value: -1000000001124}
	view := &playerView{group: chat.Settings{ChatID: id, Title: "A < B"}, zone: time.UTC}
	view.Open = []scoring.PendingPoll{
		{ChatID: other, First: "Hidden", ClosesAt: now.Add(time.Hour), MessageID: 10},
		{ChatID: id, First: "Expired", ClosesAt: now, MessageID: 11},
		{ChatID: id, First: "Next & First", Second: "Beta", ClosesAt: now.Add(time.Hour), MessageID: msg, TopicID: &topic},
		{ChatID: id, First: "Later", ClosesAt: now.Add(2 * time.Hour), MessageID: 62, TopicID: &topic},
	}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		text, rows := h.playerContent(view, locale, false)
		if !strings.Contains(text, "A &lt; B") || !strings.Contains(text, "Next &amp; First") || !strings.Contains(text, "<tg-time ") ||
			strings.Contains(text, "Hidden") || strings.Contains(text, "Expired") || strings.Contains(text, "Later") {
			t.Fatal("home must show the next accessible match and its deadline")
		}
		if len(rows) != 2 || len(rows[0]) != 1 || rows[0][0].Style != "primary" || rows[0][0].URL == nil || !strings.HasSuffix(*rows[0][0].URL, "/21/61") ||
			rows[1][0].CallbackData == nil || *rows[1][0].CallbackData != playerCallback(id, 0) {
			t.Fatal("expected a direct poll action and a group match list")
		}
	}
	view.Open = nil
	pick := scoring.ActivePrediction{ChatID: id, FirstTeamName: "Saved", SecondTeamName: "Beta", PredictedScore: competition.MatchScore{First: 2, Second: 1}, VotingOpen: true, ClosesAt: now.Add(time.Hour), PollMessageID: &msg, PollTopicID: &topic}
	for _, tc := range []struct {
		state    string
		editable bool
	}{
		{"open", true}, {"live", false}, {"closed", false}, {"deadline", false}, {"rescheduled", false}, {"missing", false}, {"other", false},
	} {
		item := pick
		switch tc.state {
		case "live":
			item.Live = true
		case "closed":
			item.PollClosed = true
		case "deadline":
			item.ClosesAt = now
		case "rescheduled":
			item.VotingOpen = false
		case "missing":
			item.PollMessageID = nil
		case "other":
			item.ChatID = other
		}
		view.Waiting = []scoring.ActivePrediction{item}
		for _, full := range []bool{false, true} {
			text, rows := h.playerContent(view, common.LocaleEN, full)
			if strings.Contains(text, "/21/61") != tc.editable || strings.Contains(text, "Saved") != (tc.state != "other") {
				t.Fatalf("wrong saved prediction state %s, full=%v", tc.state, full)
			}
			for _, row := range rows {
				for _, b := range row {
					if b.URL != nil || b.Style == "primary" {
						t.Fatal("unanswered prompt left after voting")
					}
				}
			}
		}
	}
}

func TestDailyPointsOnlyAppearAfterScoring(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	h := &UpdateHandler{Texts: texts}
	view := &playerView{}
	view.Standing = scoring.UserStanding{Rank: 4, Points: 21, Predictions: 12}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		if lines := h.dayResults(view, locale, false); len(lines) != 1 || !strings.Contains(lines[0], "21") {
			t.Fatal("only the all-time standing is relevant before the first result of the day")
		}
	}
	for _, tc := range []struct {
		n      int
		ru, en string
	}{
		{1, "матч", "match"}, {3, "матча", "matches"}, {5, "матчей", "matches"},
		{11, "матчей", "matches"}, {14, "матчей", "matches"}, {21, "матч", "matches"}, {24, "матча", "matches"},
	} {
		view.SettledToday = tc.n
		for locale, word := range map[common.LocaleCode]string{common.LocaleRU: tc.ru, common.LocaleEN: tc.en} {
			lines := h.dayResults(view, locale, false)
			want := h.Texts.Get("day.points", locale, 0, tc.n, word)
			if len(lines) != 2 || lines[0] != want {
				t.Fatalf("wrong daily score for %d matches (%s)", tc.n, locale)
			}
		}
	}
}

func TestGroupNavigationRoutesPrivateActionsToTheBot(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	h.BotUsername = "example_bot"
	s := targetTestChat(t, h, chats, common.ChatID{Value: -1000000001234})
	s.EnabledGames = []competition.GameCode{competition.GameCS2}
	if err := h.menu(t.Context(), sendTarget(s.ChatID, nil), s, false); err != nil {
		t.Fatal(err)
	}
	buttons, urls := findKeyboardButtons(*calls)
	if !slices.Equal(buttons, []string{"menu:upcoming", "menu:stats", "menu:rules", "menu:help"}) || len(urls) != 2 {
		t.Fatal("public menu should show group screens and two private handoffs")
	}
	for i, prefix := range []string{"player_", "admin_"} {
		if urls[i] != "https://t.me/example_bot?start="+prefix+strconv.FormatInt(s.ChatID.Value, 36) {
			t.Fatal("wrong private destination")
		}
	}
}

func TestCommandsRespectBotMentionsAndArguments(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	h.BotUsername = "example_bot"
	for _, tc := range []struct {
		in, out string
		ok      bool
	}{
		{"/menu@Example_Bot", "/menu", true}, {"/moderator@example_bot   add", "/moderator add", true},
		{"/teams@example_bot Team @A", "/teams Team @A", true},
		{"/menu@other_bot", "", false}, {"/menu@", "", false}, {"text @example_bot", "text @example_bot", true},
	} {
		got, ok := h.addressedText(tc.in)
		if got != tc.out || ok != tc.ok {
			t.Errorf("addressedText(%q) = %q,%t", tc.in, got, ok)
		}
	}
	msg := &Message{Chat: Chat{ID: 1, Type: "private"}, From: &User{ID: 1}, Text: strPtr("/idea@example_bot")}
	if err := h.handlePrivateMessage(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	keys, _ := findKeyboardButtons(*calls)
	if !slices.Contains(keys, "pstats:settings") || slices.Contains(keys, "pstats:results") {
		t.Fatal("feedback command did not reach feedback")
	}
}

func TestGroupedSurveySelectionAndReturnPath(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -1000000001234})
	s.Active = true
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	cb := &CallbackQuery{ID: "setup", From: User{ID: 1}, Message: &Message{MessageID: 2, Chat: Chat{ID: s.ChatID.Value, Type: "group"}}}
	run := func(data string) ([]string, string) {
		t.Helper()
		*calls = nil
		if _, err := h.routeCallback(t.Context(), cb, s, data); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		for _, b := range buttons {
			if len(chatScope(common.ChatID{Value: -9223372036854775808}).prefix()+b) > callbackDataLimit {
				t.Fatal("scoped action exceeds callback limit")
			}
		}
		return buttons, findSendOrEditBody(t, *calls)
	}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		s.Locale = locale
		var seen int
		for i, tab := range surveyTabs {
			keys, _ := run(surveyTabRoute(i))
			for _, n := range tab.questions {
				bit := 1 << (n - 1)
				if n < 1 || n > len(surveyOptionCounts) || seen&bit != 0 || !slices.Contains(keys, "settings:survey:preview:"+strconv.Itoa(n)) {
					t.Fatal("missing or duplicate question")
				}
				seen |= bit
				label := h.Texts.Get(surveyShortPrefix+strconv.Itoa(n), locale)
				if strings.HasPrefix(label, surveyShortPrefix) || utf8.RuneCountInString(label) > 26 {
					t.Fatalf("invalid question label %d", n)
				}
				back, preview := run("settings:survey:preview:" + strconv.Itoa(n))
				if !slices.Contains(back, surveyTabRoute(i)) || !strings.Contains(preview, escapeHTML(h.surveyForGroup(s, n).Question)) {
					t.Fatal("preview lost the selected category or full question")
				}
			}
		}
		if seen != setupAll {
			t.Fatal("not all questions are reachable")
		}
		for _, step := range []struct{ screen, next string }{
			{"setup:pick:0", "setup:pick:1"}, {"setup:pick:1", "setup:pick:1:1"}, {"setup:pick:1:1", "setup:pick:17:1"},
			{"setup:pick:17:1", "setup:review:17:1"}, {"setup:review:17:1", "setup:pick:17:1"},
		} {
			buttons, _ := run(step.screen)
			if !slices.Contains(buttons, step.next) {
				t.Fatalf("lost selection between %s and %s", step.screen, step.next)
			}
			if !strings.Contains(step.screen, ":review:") && containsPrefix(buttons, "setup:send:") {
				t.Fatal("publish exposed before review")
			}
		}
		_, body := run("setup:review:" + strconv.Itoa(setupAll))
		if utf8.RuneCountInString(body) > 4096 || !strings.Contains(body, h.Texts.Get("survey.multiple", locale)) || strings.Contains(body, "{0}") {
			t.Fatal("invalid all-question review")
		}
	}
}

func findSendOrEditBody(t *testing.T, calls []map[string]any) string {
	t.Helper()
	for _, c := range calls {
		if text, ok := c["text"].(string); ok && c["reply_markup"] != nil {
			return text
		}
	}
	t.Fatal("expected a rendered menu")
	return ""
}

func TestSettingsRoutesReturnToTheirOwnSection(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	s := targetTestChat(t, h, chats, common.ChatID{Value: -100})
	perms := panelControls{admin: true, settings: true, stats: true}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		s.Locale = locale
		for _, section := range h.settingsSections(s, perms) {
			if len(section.rows) > 6 {
				t.Fatalf("crowded section %s", section.category)
			}
			if key := section.titleKey + "_hint"; h.Texts.Get(key, locale) == key {
				t.Fatalf("missing hint %s", key)
			}
			for _, row := range section.rows {
				for _, b := range row {
					if b.CallbackData == nil {
						t.Fatal("inert setting")
					}
					data := *b.CallbackData
					if got := settingsCategoryForCallback(data); got != section.category {
						t.Errorf("%s returns to %s, want %s", data, got, section.category)
					}
				}
			}
		}
	}
}

func TestAppBackUsesOnlyTheScopedReturnAction(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	id := common.ChatID{Value: -1000000001234}
	s := targetTestChat(t, h, chats, id)
	s.Active = true
	chats.settings[id.Value] = s
	h.Authorization = chat.NewAuthorizationService(chats, fakeMembership{role: chat.RoleAdministrator})
	for _, tc := range []struct{ action, back string }{
		{"setup:pick:17:1", "settings:root"},
		{"setup:review:17:1", "setup:pick:17:1"},
		{"settings:survey:preview:13", "settings:survey:list:1"},
		{"settings:section:results", "settings:root"},
	} {
		view, err := h.Menu(t.Context(), common.UserID{Value: 42}, common.LocaleEN, common.MenuAction{ChatID: &id.Value, Callback: tc.action})
		if err != nil || len(view.Messages) < 1 || len(*calls) != 0 {
			t.Fatalf("invalid in-app navigation for %s", tc.action)
		}
		var response struct {
			Back string `json:"back_callback"`
		}
		if err := json.Unmarshal(view.Messages[0], &response); err != nil || response.Back != chatScope(id).prefix()+tc.back {
			t.Fatalf("incorrect return action for %s", tc.action)
		}
	}
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{button(h.Texts.Get("nav.back", common.LocaleRU), "setup:send:1")}}}
	if kb.menuBack() != "" {
		t.Fatal("a label must never mark a write as a back action")
	}
	raw, _ := json.Marshal(h.backButton(common.LocaleRU, "menu:main"))
	if strings.Contains(string(raw), "back_callback") || strings.Contains(string(raw), "\"back\"") {
		t.Fatal("app-only navigation metadata in Telegram request")
	}
}
