package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// newPhotoAcceptingServer replies "ok" to any request regardless of content
// type — unlike newRecordingServer (JSON-only; it panics on a multipart
// sendPhoto body), this is for tests that only care whether SendPhoto
// completed without error, not what exactly it uploaded (client_test.go's
// TestSendPhoto_UploadsTheImageAsAMultipartFile already covers that).
func newPhotoAcceptingServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	t.Cleanup(server.Close)
	return server
}

// progressionScoring adds ProgressionRepository on top of the regular
// group leaderboard fake, mirroring personalDataScoring's own pattern for
// PersonalBetsRepository.
type progressionScoring struct {
	*dataScoring
	points          []scoring.ProgressionPoint
	requestedChat   common.ChatID
	requestedPeriod scoring.StatsPeriod
}

func (s *progressionScoring) PointsProgression(_ context.Context, chatID common.ChatID, period scoring.StatsPeriod) ([]scoring.ProgressionPoint, error) {
	s.requestedChat = chatID
	s.requestedPeriod = period
	return s.points, nil
}

func newProgressionTestHandler(t *testing.T) (*UpdateHandler, chat.Settings) {
	t.Helper()
	srv, _ := newRecordingServer(t)
	t.Cleanup(srv.Close)
	handler, chats := newTestHandler(t, srv)
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}
	_, _ = chats.Save(context.Background(), settings)
	return handler, settings
}

// TestSendProgressionChart_DrawsEveryoneWhenAskedFromTheGroupItself covers
// the "all participants in the group" half of the feature: a chart
// requested with target.chatID == settings.ChatID (i.e. asked for directly
// in the group, not proxied from a DM) must not restrict to one user.
func TestSendProgressionChart_DrawsEveryoneWhenAskedFromTheGroupItself(t *testing.T) {
	handler, settings := newProgressionTestHandler(t)
	base := time.Now()
	prog := &progressionScoring{dataScoring: &dataScoring{}, points: []scoring.ProgressionPoint{
		{UserID: common.UserID{Value: 1}, DisplayName: "Alex", PlayedAt: base, Points: 2},
		{UserID: common.UserID{Value: 2}, DisplayName: "Sam", PlayedAt: base, Points: 1},
	}}
	handler.Scoring = prog
	srv := newPhotoAcceptingServer(t)
	handler.Client = NewClient(Config{BaseURL: srv.URL, Token: "test-token"}, srv.Client())

	target := sendTarget(settings.ChatID, nil) // same chat as settings.ChatID => group context
	if err := handler.sendRankingChart(context.Background(), target, settings, scoring.AllTime(), common.UserID{Value: 1}, false, "rank:p:a:0"); err != nil {
		t.Fatal(err)
	}
	if prog.requestedChat != settings.ChatID {
		t.Fatalf("expected PointsProgression to be scoped to the chat, got %+v", prog.requestedChat)
	}
}

// TestSendProgressionChart_DrawsOnlyViewerWhenAskedFromADM covers the
// personal half: a chart asked for from a DM (target.chatID differs from
// the managed chat's own id) must draw only the viewer, not everyone.
func TestSendProgressionChart_DrawsOnlyViewerWhenAskedFromADM(t *testing.T) {
	handler, settings := newProgressionTestHandler(t)
	base := time.Now()
	prog := &progressionScoring{dataScoring: &dataScoring{}, points: []scoring.ProgressionPoint{
		{UserID: common.UserID{Value: 1}, DisplayName: "Alex", PlayedAt: base, Points: 2},
		{UserID: common.UserID{Value: 2}, DisplayName: "Sam", PlayedAt: base, Points: 1},
	}}
	handler.Scoring = prog
	srv := newPhotoAcceptingServer(t)
	handler.Client = NewClient(Config{BaseURL: srv.URL, Token: "test-token"}, srv.Client())

	dmTarget := sendTarget(common.ChatID{Value: 999}, nil) // an admin's own DM, not the managed chat
	if err := handler.sendRankingChart(context.Background(), dmTarget, settings, scoring.AllTime(), common.UserID{Value: 1}, false, "rank:p:a:0"); err != nil {
		t.Fatal(err)
	}
}

func TestSendProgressionChart_RepliesWithEmptyTextWhenNoData(t *testing.T) {
	handler, settings := newProgressionTestHandler(t)
	handler.Scoring = &progressionScoring{dataScoring: &dataScoring{}}

	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler.Client = NewClient(Config{BaseURL: srv.URL, Token: "test-token"}, srv.Client())

	target := sendTarget(settings.ChatID, nil)
	if err := handler.sendRankingChart(context.Background(), target, settings, scoring.AllTime(), common.UserID{Value: 1}, false, "rank:p:a:0"); err != nil {
		t.Fatal(err)
	}
	text := recordedText((*calls)[0])
	if text != ru(t, "chart.empty") {
		t.Fatalf("expected the empty-chart message, got %q", text)
	}
}

// TestSendRankChart_DrawsEveryoneWhenAskedFromTheGroupItself mirrors
// TestSendProgressionChart_DrawsEveryoneWhenAskedFromTheGroupItself for the
// rank-movement chart.
func TestSendRankChart_DrawsEveryoneWhenAskedFromTheGroupItself(t *testing.T) {
	handler, settings := newProgressionTestHandler(t)
	base := time.Now()
	prog := &progressionScoring{dataScoring: &dataScoring{}, points: []scoring.ProgressionPoint{
		{UserID: common.UserID{Value: 1}, DisplayName: "Alex", PlayedAt: base, Points: 2},
		{UserID: common.UserID{Value: 2}, DisplayName: "Sam", PlayedAt: base, Points: 1},
	}}
	handler.Scoring = prog
	srv := newPhotoAcceptingServer(t)
	handler.Client = NewClient(Config{BaseURL: srv.URL, Token: "test-token"}, srv.Client())

	target := sendTarget(settings.ChatID, nil)
	if err := handler.sendRankingChart(context.Background(), target, settings, scoring.AllTime(), common.UserID{Value: 1}, true, "rank:p:a:0"); err != nil {
		t.Fatal(err)
	}
	if prog.requestedChat != settings.ChatID {
		t.Fatalf("expected PointsProgression to be scoped to the chat, got %+v", prog.requestedChat)
	}
}

func TestSendRankChart_RepliesWithEmptyTextWhenNoData(t *testing.T) {
	handler, settings := newProgressionTestHandler(t)
	handler.Scoring = &progressionScoring{dataScoring: &dataScoring{}}

	srv, calls := newRecordingServer(t)
	defer srv.Close()
	handler.Client = NewClient(Config{BaseURL: srv.URL, Token: "test-token"}, srv.Client())

	target := sendTarget(settings.ChatID, nil)
	if err := handler.sendRankingChart(context.Background(), target, settings, scoring.AllTime(), common.UserID{Value: 1}, true, "rank:p:a:0"); err != nil {
		t.Fatal(err)
	}
	text := recordedText((*calls)[0])
	if text != ru(t, "chart.empty") {
		t.Fatalf("expected the empty-chart message, got %q", text)
	}
}

func TestPublishGroupChartDoesNotReplyToEphemeralMenu(t *testing.T) {
	handler, settings := newProgressionTestHandler(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.FormValue("reply_parameters") != "" || r.FormValue("ephemeral_message_parameters") != "" {
			t.Errorf("public chart included a private reply target: %v", r.MultipartForm.Value)
		}
		if r.FormValue("message_thread_id") != "42" {
			t.Errorf("chart lost the forum topic: %v", r.MultipartForm.Value)
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer server.Close()
	handler.Client = NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
	var ephemeralID, topicID int64 = 10, 42
	ctx := context.WithValue(context.Background(), presentationKey{}, &presentation{
		chatID: settings.ChatID.Value, userID: 1, ephemeralID: &ephemeralID, callbackID: "cb",
	})
	if err := handler.publishChart(ctx, sendTarget(settings.ChatID, &topicID), []byte("PNG")); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyChartsReturnToFilteredBoard(t *testing.T) {
	h, s, ids, calls := setupCleanupTest(t)
	repo := &progressionScoring{dataScoring: &dataScoring{}}
	h.Scoring = repo
	for _, tc := range []struct {
		period scoring.StatsPeriod
		back   string
	}{
		{scoring.AllTime(), "g:stats"},
		{scoring.ForYear(2026).ForGame(competition.GameCS2), "rank:years"},
		{scoring.ForMonth(2026, time.September).ForGame(competition.GameDota2), "rank:months:2026"},
		{scoring.ForEvent(ids[0]), tournamentDetailsRoute(ids[0], false, 7)},
		{scoring.ForEvent(ids[0]), "rank:events:3"},
	} {
		board := sampleCallback(leaderboardPageData(tc.period, 2, tc.back, scoring.OrderAccuracy), true)
		for _, rank := range []bool{false, true} {
			*calls = nil
			data := chartRoute(board, rank)
			if len(chatScope(common.ChatID{Value: -1 << 63}).prefix()+data) > 64 {
				t.Fatal("oversized chart button")
			}
			if _, err := h.routeCallback(t.Context(), dmCallback(data), s, data); err != nil {
				t.Fatal(err)
			}
			buttons, _ := findKeyboardButtons(*calls)
			if len(buttons) != 1 || buttons[0] != board || !reflect.DeepEqual(repo.requestedPeriod, tc.period) || repo.requestedChat != s.ChatID {
				t.Fatalf("chart lost context: %v", buttons)
			}
		}
	}
}
