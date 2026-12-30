package telegram

import (
	"context"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func newEventBetsTestHandler(t *testing.T) (*UpdateHandler, *[]map[string]any, chat.Settings, common.EventID) {
	t.Helper()
	srv, calls := newRecordingServer(t)
	t.Cleanup(srv.Close)
	handler, chats := newTestHandler(t, srv)
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}
	_, _ = chats.Save(context.Background(), settings)
	eventID := common.NewEventID()
	return handler, calls, settings, eventID
}

// TestRenderEventBets_ShowsOwnMatchesScopedToTheTournament covers the "my
// results in this tournament" half of the feature: it must call
// UserBetsForEvent (not the all-chats/all-time UserBets) and render the
// per-match lines it returns.
func TestRenderEventBets_ShowsOwnMatchesScopedToTheTournament(t *testing.T) {
	handler, calls, settings, eventID := newEventBetsTestHandler(t)
	viewer := common.UserID{Value: 42}
	personal := &personalDataScoring{
		dataScoring: &dataScoring{},
		bets: []scoring.UserBet{
			{
				PlayedAt: time.Now(), ChatID: settings.ChatID, ChatTitle: "Office CS2",
				FirstTeamName: "Spirit", SecondTeamName: "NAVI",
				PredictedScore: competition.MatchScore{First: 2, Second: 0}, ActualScore: competition.MatchScore{First: 2, Second: 0},
				Correct: true, Points: 2,
			},
		},
	}
	handler.Scoring = personal

	target := sendTarget(settings.ChatID, nil)
	if err := handler.renderEventBets(context.Background(), target, settings, eventDetail{event: eventID, origin: 'l'}, viewer, "", viewer, cbStatsEvent(eventID)); err != nil {
		t.Fatal(err)
	}
	if personal.betsChatID == nil || *personal.betsChatID != settings.ChatID {
		t.Fatalf("expected UserBetsForEvent to be scoped to the chat, got %+v", personal.betsChatID)
	}
	body := recordedText((*calls)[0])
	if !strings.Contains(body, "Spirit") || !strings.Contains(body, "NAVI") {
		t.Fatalf("expected the match to be rendered, got %q", body)
	}
	if !strings.Contains(body, ru(t, "evbets.title_mine")) {
		t.Fatalf("expected the 'my matches' title, got %q", body)
	}
}

// TestRenderEventBets_ShowsAnotherParticipantsMatchesWithTheirName covers
// the "table for a chosen participant" half — the title must name the
// subject, not read as if it were the viewer's own results.
func TestRenderEventBets_ShowsAnotherParticipantsMatchesWithTheirName(t *testing.T) {
	handler, calls, settings, eventID := newEventBetsTestHandler(t)
	viewer := common.UserID{Value: 42}
	subject := common.UserID{Value: 99}
	personal := &personalDataScoring{
		dataScoring: &dataScoring{},
		bets: []scoring.UserBet{
			{PlayedAt: time.Now(), ChatID: settings.ChatID, FirstTeamName: "FaZe", SecondTeamName: "G2",
				PredictedScore: competition.MatchScore{First: 1, Second: 2}, ActualScore: competition.MatchScore{First: 1, Second: 2}, Points: 2},
		},
	}
	handler.Scoring = personal

	target := sendTarget(settings.ChatID, nil)
	if err := handler.renderEventBets(context.Background(), target, settings, eventDetail{event: eventID, origin: 'l', subject: subject}, subject, "Другой участник", viewer, (eventDetail{event: eventID, origin: 'l', picker: true}).route(0)); err != nil {
		t.Fatal(err)
	}
	body := recordedText((*calls)[0])
	if !strings.Contains(body, "Другой участник") {
		t.Fatalf("expected the subject's name in the title, got %q", body)
	}
	if strings.Contains(body, ru(t, "evbets.title_mine")) {
		t.Fatalf("must not use the 'my matches' title for someone else's results, got %q", body)
	}
}

// TestRenderEventParticipantPicker_ListsEveryLeaderboardEntryAsAButton
// covers the participant picker: every standing becomes its own button
// carrying that participant's id, so tapping it opens their table.
func TestRenderEventParticipantPicker_ListsEveryLeaderboardEntryAsAButton(t *testing.T) {
	handler, calls, settings, eventID := newEventBetsTestHandler(t)
	handler.Scoring = &dataScoring{leaderboard: []scoring.UserStanding{
		{UserID: common.UserID{Value: 1}, DisplayName: "Alex", Points: 9, Rank: 1},
		{UserID: common.UserID{Value: 2}, DisplayName: "Sam", Points: 5, Rank: 2},
	}}

	target := sendTarget(settings.ChatID, nil)
	if err := handler.renderEventParticipantPicker(context.Background(), target, settings, eventDetail{event: eventID, origin: 'l', picker: true}); err != nil {
		t.Fatal(err)
	}
	labels := buttonLabels(t, (*calls)[0])
	if !containsAll(labels, "Alex", "Sam") {
		t.Fatalf("expected a button per participant, got %v", labels)
	}
	cds, _ := findKeyboardButtons(*calls)
	if !containsPrefix(cds, (eventDetail{event: eventID, origin: 'l', subject: common.UserID{Value: 1}}).route(0)) {
		t.Fatalf("expected a callback targeting participant 1, got %v", cds)
	}
}

func TestEventDetailSizeAndOrigin(t *testing.T) {
	id := common.NewEventID()
	for _, back := range []string{"rank:events:27", tournamentDetailsRoute(id, false, 500), tournamentDetailsRoute(id, true, 500)} {
		d := eventDetailFromBoard(id, 26, back)
		d.subject.Value = 1<<63 - 1
		d.page = 39
		data := d.route(39)
		if len(chatScope(common.ChatID{Value: -1 << 63}).prefix()+data) > 64 {
			t.Fatal("oversized callback")
		}
		got, ok := parseEventDetail(strings.TrimPrefix(data, "rank:b"))
		if !ok || got != d || got.back() != eventBoardRoute(id, 26, back) {
			t.Fatal("lost event or page")
		}
	}
}

func TestEventDetailPrivateLinkAndRevocation(t *testing.T) {
	h, calls, s, id := newEventBetsTestHandler(t)
	h.BotUsername = "example_bot"
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleMember})
	repo := &personalDataScoring{dataScoring: &dataScoring{}}
	for range 200 {
		repo.bets = append(repo.bets, scoring.UserBet{ChatID: s.ChatID, FirstTeamName: strings.Repeat("A", 32), SecondTeamName: strings.Repeat("B", 32)})
	}
	h.Scoring = repo
	d := eventDetailFromBoard(id, 2, "rank:events:3")
	row := h.eventDetailButtons(s, d, false)
	if len(row) != 2 || row[0].URL == nil || row[1].URL == nil {
		t.Fatal("group must hand off to private chat")
	}
	_, token, ok := strings.Cut(*row[0].URL, "?start=")
	if !ok || len(token) > 64 {
		t.Fatal("invalid start token")
	}
	open := func() {
		t.Helper()
		if err := h.startLink(t.Context(), sendTarget(common.ChatID{Value: 1}, nil), common.UserID{Value: 1}, s.Locale, "/start "+token); err != nil {
			t.Fatal(err)
		}
	}
	open()
	buttons, _ := findKeyboardButtons(*calls)
	if repo.betsChatID == nil || *repo.betsChatID != s.ChatID || !containsPrefix(buttons, d.route(1)) || len(lastText(*calls)) > 4096 {
		t.Fatal("private history not scoped or paginated")
	}
	*calls = nil
	if err := h.handleCallback(t.Context(), dmCallback(chatScope(s.ChatID).prefix()+d.route(39))); err != nil {
		t.Fatal(err)
	}
	buttons, _ = findKeyboardButtons(*calls)
	if !containsPrefix(buttons, d.route(38)) || !containsPrefix(buttons, d.back()) {
		t.Fatal("missing last page return")
	}
	repo.betsChatID = nil
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleLeft})
	open()
	if repo.betsChatID != nil {
		t.Fatal("read after leaving")
	}
}

func TestEventParticipantReturnsToPickerPage(t *testing.T) {
	h, calls, s, id := newEventBetsTestHandler(t)
	h.Authorization = chat.NewAuthorizationService(h.Chats, fakeMembership{role: chat.RoleMember})
	repo := &personalDataScoring{dataScoring: &dataScoring{}}
	for i := range 9 {
		repo.leaderboard = append(repo.leaderboard, scoring.UserStanding{UserID: common.UserID{Value: int64(i + 1)}, DisplayName: "Player", Rank: i + 1})
	}
	h.Scoring = repo
	d := eventDetailFromBoard(id, 3, "rank:events:7")
	d.picker = true
	tap := func(data string) []string {
		t.Helper()
		*calls = nil
		if err := h.handleCallback(t.Context(), dmCallback(chatScope(s.ChatID).prefix()+data)); err != nil {
			t.Fatal(err)
		}
		buttons, _ := findKeyboardButtons(*calls)
		return buttons
	}
	picker := d.route(1)
	d.picker = false
	d.subject.Value = 9
	if !containsPrefix(tap(picker), d.route(0)) || !containsPrefix(tap(d.route(0)), picker) || repo.userID != d.subject {
		t.Fatal("lost participant or picker page")
	}
	repo.betsChatID = nil
	d.subject.Value = 10
	tap(d.route(0))
	if repo.betsChatID != nil {
		t.Fatal("read outside standings")
	}
}
