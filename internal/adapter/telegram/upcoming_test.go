package telegram

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func TestUpcoming_GroupsEventsAndLocalDates(t *testing.T) {
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		t.Run(locale.Tag(), func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, _ := newTestHandler(t, server)
			now := time.Date(2026, 9, 8, 20, 0, 0, 0, time.UTC)
			h.Clock = common.FixedClock(now)
			settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: locale, Timezone: "Europe/Moscow"}
			a, b := common.NewEventID(), common.NewEventID()
			format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
			makeMatch := func(event common.EventID, name string, offset time.Duration, stage string) competition.Match {
				when := now.Add(offset)
				return competition.Match{ID: common.NewMatchID(), EventID: event, ScheduledAt: &when, Format: format,
					FirstTeam: &competition.Team{Name: name}, Stage: &stage}
			}
			// Both the subscriptions and each event's matches arrive out of order.
			h.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{EventID: b}, {EventID: a}}}
			h.Catalog = &dataCatalog{
				events: map[common.EventID]competition.Event{
					a: {ID: a, Name: "Cup <A>"}, b: {ID: b, Name: "Cup B"},
				},
				unstartedMatches: map[common.EventID][]competition.Match{
					a: {makeMatch(a, "A2", 90*time.Minute, "  "), makeMatch(a, "A&B", 30*time.Minute, " Group <B> ")},
					b: {makeMatch(b, "B1", 45*time.Minute, "Group A")},
				},
			}
			if err := h.upcoming(context.Background(), sendTarget(settings.ChatID, nil), settings); err != nil {
				t.Fatal(err)
			}
			want := h.Texts.Get("upcoming.title", locale) + "\n\n" +
				"<b>Cup &lt;A&gt;</b>\n\n<i>08.09 · " + h.Texts.Get("upcoming.today", locale) + "</i>\n" +
				"🕒 <code>23:30</code> <b>A&amp;B</b> — <b>TBD</b>\n  BO3 · Group &lt;B&gt;\n\n" +
				"<i>09.09 · " + h.Texts.Get("upcoming.tomorrow", locale) + "</i>\n" +
				"🕒 <code>00:30</code> <b>A2</b> — <b>TBD</b>\n  BO3\n\n" +
				"<b>Cup B</b>\n\n<i>08.09 · " + h.Texts.Get("upcoming.today", locale) + "</i>\n" +
				"🕒 <code>23:45</code> <b>B1</b> — <b>TBD</b>\n  BO3 · Group A"
			if got := lastText(*calls); got != want {
				t.Fatalf("schedule:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestUpcoming_LimitsNearestEligibleMatchesBeforeGrouping(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	now := time.Date(2026, 9, 8, 10, 0, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: "UTC"}
	a, b := common.NewEventID(), common.NewEventID()
	h.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{EventID: a}, {EventID: b}}}
	catalog := &dataCatalog{unstartedMatches: make(map[common.EventID][]competition.Match)}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	for i := 11; i >= 0; i-- {
		event := a
		if i%2 != 0 {
			event = b
		}
		when := now.Add(time.Duration(i) * time.Hour)
		catalog.unstartedMatches[event] = append(catalog.unstartedMatches[event], competition.Match{
			ID: common.NewMatchID(), EventID: event, ScheduledAt: &when, Format: format,
			SecondTeam: &competition.Team{Name: fmt.Sprintf("Team %02d", i)},
		})
	}
	catalog.unstartedMatches[a] = append(catalog.unstartedMatches[a],
		competition.Match{EventID: a, FirstTeam: &competition.Team{Name: "Unscheduled"}},
		competition.Match{EventID: a, ScheduledAt: &now})
	h.Catalog = catalog
	if err := h.upcoming(context.Background(), sendTarget(settings.ChatID, nil), settings); err != nil {
		t.Fatal(err)
	}
	body := lastText(*calls)
	if strings.Count(body, "<code>") != 10 || strings.Contains(body, "Unscheduled") {
		t.Fatalf("expected ten scheduled matches with at least one participant: %s", body)
	}
	for i := range 12 {
		if got := strings.Contains(body, fmt.Sprintf("Team %02d", i)); got != (i < 10) {
			t.Errorf("Team %02d included = %v, want %v", i, got, i < 10)
		}
	}
	// Missing event metadata yields the same fallback name, but distinct IDs
	// must still produce separate tournament groups.
	if strings.Count(body, "<b>Турнир</b>") != 2 {
		t.Fatalf("different event IDs with the same name were merged: %s", body)
	}
}

// TestUpcoming_RendersBroadcastLinkPerChatLanguage covers the whole stream
// line: the platform-named link, the "· EN" marker that appears only when
// the chat's own language wasn't available, and the silence for a match
// whose only broadcast is an unofficial community channel.
func TestUpcoming_RendersBroadcastLinkPerChatLanguage(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	now := time.Date(2026, 9, 18, 10, 0, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: "UTC"}
	russian, english, community := common.NewEventID(), common.NewEventID(), common.NewEventID()
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	first, second, third := now.Add(time.Hour), now.Add(2*time.Hour), now.Add(3*time.Hour)
	h.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{EventID: russian}, {EventID: english}, {EventID: community}}}
	match := func(event common.EventID, at time.Time, a, b string, streams []competition.Stream) competition.Match {
		return competition.Match{ID: common.NewMatchID(), EventID: event, ScheduledAt: &at, Format: format,
			FirstTeam: &competition.Team{Name: a}, SecondTeam: &competition.Team{Name: b}, Streams: streams}
	}
	enMain := competition.Stream{Language: "en", URL: "https://kick.com/cct_cs2", Main: true, Official: true}
	ruCommunity := competition.Stream{Language: "ru", URL: "https://www.twitch.tv/betboom_cs_ru3"}
	h.Catalog = &dataCatalog{
		events: map[common.EventID]competition.Event{
			russian: {ID: russian, Name: "RU Cup"}, english: {ID: english, Name: "EN Cup"}, community: {ID: community, Name: "Dark Cup"},
		},
		unstartedMatches: map[common.EventID][]competition.Match{
			russian: {match(russian, first, "A", "B", []competition.Stream{
				{Language: "ru", URL: "https://vkvideo.ru/official_ru", Official: true}, enMain})},
			english:   {match(english, second, "C", "D", []competition.Stream{ruCommunity, enMain})},
			community: {match(community, third, "E", "F", []competition.Stream{ruCommunity})},
		},
	}
	if err := h.upcoming(context.Background(), sendTarget(settings.ChatID, nil), settings); err != nil {
		t.Fatal(err)
	}
	body := lastText(*calls)

	// The chat's own language: named by platform, no language marker.
	if want := `📺 <a href="https://vkvideo.ru/official_ru">VK Video</a>`; !strings.Contains(body, want+"\n") {
		t.Fatalf("expected the Russian broadcast link %q with no language marker in:\n%s", want, body)
	}
	// No Russian broadcast: the English one, marked as such.
	if want := `📺 <a href="https://kick.com/cct_cs2">Kick</a> · EN`; !strings.Contains(body, want) {
		t.Fatalf("expected the English fallback link %q in:\n%s", want, body)
	}
	if strings.Contains(body, "betboom_cs_ru3") {
		t.Fatalf("an unofficial community stream must never be linked:\n%s", body)
	}
	if got := strings.Count(body, "📺"); got != 2 {
		t.Fatalf("expected exactly 2 broadcast lines (the community-only match has none), got %d in:\n%s", got, body)
	}
}

// Every screen suppresses Telegram's link preview — an auto-expanded stream
// thumbnail would dwarf the match list it belongs to.
func TestUpcoming_DisablesLinkPreview(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	now := time.Date(2026, 9, 18, 10, 0, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: "UTC"}
	event := common.NewEventID()
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	at := now.Add(time.Hour)
	h.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{EventID: event}}}
	h.Catalog = &dataCatalog{
		events: map[common.EventID]competition.Event{event: {ID: event, Name: "Cup"}},
		unstartedMatches: map[common.EventID][]competition.Match{event: {{
			ID: common.NewMatchID(), EventID: event, ScheduledAt: &at, Format: format,
			FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"},
			Streams: []competition.Stream{{Language: "en", URL: "https://kick.com/cct_cs2", Main: true, Official: true}},
		}}},
	}
	if err := h.upcoming(context.Background(), sendTarget(settings.ChatID, nil), settings); err != nil {
		t.Fatal(err)
	}
	last := (*calls)[len(*calls)-1]
	options, ok := last["link_preview_options"].(map[string]any)
	if !ok || options["is_disabled"] != true {
		t.Fatalf("expected link_preview_options.is_disabled = true, got %v", last["link_preview_options"])
	}
}

// "Nothing upcoming" means two different things, and the screen has to
// tell them apart: a chat that follows nothing needs to be pointed at the
// tournament list, while one that follows a tournament with no published
// schedule is waiting.
func TestUpcoming_EmptyStateDependsOnWhetherTheChatFollowsAnything(t *testing.T) {
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleEN, Timezone: "UTC",
		EnabledGames: []competition.GameCode{competition.GameCS2}}

	t.Run("nothing followed", func(t *testing.T) {
		server, calls := newRecordingServer(t)
		defer server.Close()
		h, _ := newTestHandler(t, server)
		if err := h.upcoming(context.Background(), sendTarget(settings.ChatID, nil), settings); err != nil {
			t.Fatal(err)
		}
		if got, want := lastText(*calls), h.Texts.Get("upcoming.no_subscriptions_group", settings.Locale); !strings.Contains(got, want) {
			t.Fatalf("empty schedule = %q, want it to explain %q", got, want)
		}
	})

	t.Run("followed but unscheduled", func(t *testing.T) {
		server, calls := newRecordingServer(t)
		defer server.Close()
		h, _ := newTestHandler(t, server)
		event := common.NewEventID()
		h.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{EventID: event}}}
		h.Catalog = &dataCatalog{events: map[common.EventID]competition.Event{event: {ID: event, Name: "Cup"}}}
		if err := h.upcoming(context.Background(), sendTarget(settings.ChatID, nil), settings); err != nil {
			t.Fatal(err)
		}
		if got, want := lastText(*calls), h.Texts.Get("upcoming.title", settings.Locale)+"\n\n"+h.Texts.Get("upcoming.empty", settings.Locale); got != want {
			t.Fatalf("empty schedule = %q, want %q", got, want)
		}
	})
}

func TestUpcomingPollLinksStayInSelectedChat(t *testing.T) {
	for _, status := range []prediction.PollStatus{prediction.PollOpen, prediction.PollClosed, prediction.PollCancelled} {
		t.Run(string(status), func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, _ := newTestHandler(t, server)
			id := common.ChatID{Value: -1001234567890}
			event := common.NewEventID()
			match := common.NewMatchID()
			when := h.Clock.Now().Add(time.Hour)
			format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
			h.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{EventID: event}}}
			h.Catalog = &dataCatalog{events: map[common.EventID]competition.Event{event: {ID: event, Name: "Cup"}}, unstartedMatches: map[common.EventID][]competition.Match{event: {{ID: match, EventID: event, ScheduledAt: &when, Format: format, FirstTeam: &competition.Team{Name: "A"}}}}}
			repo := newInMemoryPredictions()
			message, topic := int64(42), int64(17)
			_, _ = repo.SavePoll(context.Background(), prediction.Poll{ID: common.NewPollID(), MatchID: match, ChatID: id, TopicID: &topic, TelegramMessageID: &message, Status: status, ClosesAt: when})
			other := int64(99)
			_, _ = repo.SavePoll(context.Background(), prediction.Poll{ID: common.NewPollID(), MatchID: match, ChatID: common.ChatID{Value: -1009999999999}, TelegramMessageID: &other, Status: prediction.PollOpen})
			h.Predictions = prediction.NewService(repo, nil, h.Clock)
			if err := h.upcoming(context.Background(), sendTarget(id, nil), chat.Settings{ChatID: id, Locale: common.LocaleRU, Timezone: "UTC"}); err != nil {
				t.Fatal(err)
			}
			text := lastText(*calls)
			want := status != prediction.PollCancelled
			if strings.Contains(text, "https://t.me/c/1234567890/17/42") != want {
				t.Fatalf("poll link: %s", text)
			}
			if strings.Contains(text, "9999999999") {
				t.Fatal("cross-chat poll link")
			}
		})
	}
}

func TestUpcomingWidgetDistinguishesLiveAndPostponedMatches(t *testing.T) {
	when := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	items := []upcomingMatch{
		{when: when, match: competition.Match{Status: competition.MatchRunning}},
		{when: when, match: competition.Match{Status: competition.MatchPostponed}},
		{when: when, match: competition.Match{Status: competition.MatchNotStarted}},
	}
	view := upcomingWidgetView(items, chat.Settings{Locale: common.LocaleRU}, "Ближайшие")
	rows := view.Panels[0].Rows
	for i, prefix := range []string{"🔴 04.12", "⏸ 04.12", "04.12"} {
		if !strings.HasPrefix(rows[i].Note, prefix) {
			t.Fatalf("row %d: want prefix %q, got %q", i, prefix, rows[i].Note)
		}
	}
}

func TestUpcomingVoteRowsByDeadline(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	chatID := common.ChatID{Value: -1001234567890}
	repo := newInMemoryPredictions()
	h.Predictions = prediction.NewService(repo, nil, h.Clock)
	var items []upcomingMatch
	for i, minutes := range []int{50, 20, 30, 40, 0, 1, 2, 3} {
		msg, topic := int64(100+i), int64(17)
		m := competition.Match{ID: common.NewMatchID(), Status: competition.MatchNotStarted, FirstTeam: &competition.Team{Name: "North"}, SecondTeam: &competition.Team{Name: "Orbit"}}
		switch i {
		case 5:
			m.Status = competition.MatchRunning
		case 6:
			m.ActualStartedAt = &now
		case 7:
			msg = 0
		}
		deadline := now.Add(time.Duration(minutes) * time.Minute)
		m.ScheduledAt = &deadline
		items = append(items, upcomingMatch{match: m, when: deadline.In(time.FixedZone("MSK", 3*3600))})
		_, err := repo.SavePoll(context.Background(), prediction.Poll{ID: common.NewPollID(), MatchID: m.ID, ChatID: chatID, TopicID: &topic, TelegramMessageID: &msg, Status: prediction.PollOpen, ClosesAt: now.Add(time.Duration(minutes) * time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := h.attachUpcomingPolls(context.Background(), chatID, items); err != nil {
		t.Fatal(err)
	}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		body, rows := h.renderUpcomingGroups(items, chat.Settings{Locale: locale}, now)
		if strings.Count(body, "North") != 4 || strings.Contains(body, "/17/101") {
			t.Fatal("duplicated open votes or lost inactive matches")
		}
		if len(rows) != 4 {
			t.Fatalf("rows: %v", rows)
		}
		for j, row := range rows {
			if len(row) != 1 || row[0].URL == nil || *row[0].URL != fmt.Sprintf("https://t.me/c/1234567890/17/%d", 100+(j+1)%4) || !strings.Contains(row[0].Text, fmt.Sprintf("15:%d · North — Orbit", 20+j*10)) {
				t.Fatalf("button: %+v", row)
			}
		}
	}
}

func TestUpcomingLinksFollowOriginalPoll(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	id := common.ChatID{Value: -1001234567890}
	now := h.Clock.Now()
	deadline := now.Add(time.Hour)
	later := deadline.Add(time.Hour)
	a := &competition.Team{ID: common.NewTeamID(), Name: "Alpha"}
	b := &competition.Team{ID: common.NewTeamID(), Name: "Bravo"}
	c := &competition.Team{ID: common.NewTeamID(), Name: "Charlie"}
	for _, tc := range []struct {
		name          string
		first, second *competition.Team
		start         *time.Time
		status        prediction.PollStatus
		link, vote    bool
	}{
		{"swapped", b, a, &deadline, prediction.PollOpen, true, true},
		{"rescheduled", a, b, &later, prediction.PollOpen, false, false},
		{"missing time", a, b, nil, prediction.PollOpen, false, false},
		{"participant changed", a, c, &deadline, prediction.PollOpen, false, false},
		{"participant missing", a, nil, &deadline, prediction.PollOpen, false, false},
		{"historical link", b, a, &later, prediction.PollClosed, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newInMemoryPredictions()
			h.Predictions = prediction.NewService(repo, nil, h.Clock)
			msg := int64(42)
			m := competition.Match{ID: common.NewMatchID(), Status: competition.MatchPostponed, ScheduledAt: tc.start, FirstTeam: tc.first, SecondTeam: tc.second}
			_, err := repo.SavePoll(t.Context(), prediction.Poll{ID: common.NewPollID(), MatchID: m.ID, ChatID: id, TelegramMessageID: &msg, Status: tc.status, ClosesAt: deadline, FirstTeamID: a.ID, SecondTeamID: b.ID})
			if err != nil {
				t.Fatal(err)
			}
			items := []upcomingMatch{{match: m, when: deadline}}
			if err := h.attachUpcomingPolls(t.Context(), id, items); err != nil {
				t.Fatal(err)
			}
			item := items[0]
			if (item.pollURL != "") != tc.link || item.votingOpen != tc.vote || (!tc.link && !item.closesAt.IsZero()) {
				t.Error("wrong link or deadline")
			}
			if tc.link && (item.match.FirstTeam != a || item.match.SecondTeam != b) {
				t.Error("different order from published options")
			}
			if tc.vote {
				_, rows := h.renderUpcomingGroups(items, chat.Settings{Locale: common.LocaleRU}, now)
				if len(rows) != 1 || !strings.Contains(rows[0][0].Text, "Alpha — Bravo") {
					t.Error("wrong vote button order")
				}
			}
		})
	}
}

func TestOpenVoteKeepsStartStreamAndFlags(t *testing.T) {
	srv, _ := newRecordingServer(t)
	defer srv.Close()
	h, _ := newTestHandler(t, srv)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	stage := "A & B"
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	item := upcomingMatch{eventName: "Cup <1>", votingOpen: true, preferHLTVFlags: true, pollURL: "https://t.me/c/1234567890/42", when: now.Add(time.Hour), closesAt: now.Add(45 * time.Minute), match: competition.Match{
		Status: competition.MatchPostponed, Format: format, Stage: &stage,
		FirstTeam: &competition.Team{Name: "North", Location: "FR", HLTVLocation: "DE"}, SecondTeam: &competition.Team{Name: "Orbit"},
		Streams: []competition.Stream{{URL: "https://kick.com/cct_cs2", Official: true, Language: "en", Main: true}},
	}}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		body, rows := h.renderUpcomingGroups([]upcomingMatch{item}, chat.Settings{Locale: locale, Timezone: "UTC"}, now)
		for _, want := range []string{"UTC", "Cup &lt;1&gt;", "BO3", "A &amp; B", "⏸", "13:00", "https://kick.com/cct_cs2"} {
			if !strings.Contains(body, want) {
				t.Fatalf("missing %s in %s", want, body)
			}
		}
		if strings.Contains(body, "North") || strings.Contains(body, item.pollURL) || len(rows) != 1 || !strings.Contains(rows[0][0].Text, "12:45 · 🇩🇪 North — Orbit") {
			t.Fatal("incorrect vote action")
		}
	}
}
