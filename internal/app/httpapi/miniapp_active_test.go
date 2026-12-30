package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// The two screens that aren't about the past: what is running right now,
// and what has been won — the second of which belongs to a chat, because
// first place among four friends and among forty are different things.

type stubActive struct {
	active    []scoring.ActivePrediction
	medals    []scoring.EventMedal
	standings []scoring.UserChatStanding
}

func (s *stubActive) PredictionChats(context.Context, common.UserID, competition.GameCode, *common.ChatID, time.Time) ([]common.ChatID, error) {
	var ids []common.ChatID
	for _, row := range s.active {
		ids = append(ids, row.ChatID)
	}
	return ids, nil
}
func (s *stubActive) PredictionsForChats(context.Context, common.UserID, competition.GameCode, []common.ChatID, time.Time) ([]scoring.ActivePrediction, []scoring.OpenPrediction, error) {
	return s.active, nil, nil
}
func (s *stubActive) UserMedals(context.Context, common.UserID) ([]scoring.EventMedal, error) {
	return s.medals, nil
}
func (s *stubActive) UserPredictionChats(context.Context, common.UserID) ([]scoring.UserChatStanding, error) {
	return s.standings, nil
}
func (s *stubActive) UserChatStatsForPeriod(context.Context, common.UserID, scoring.StatsPeriod) ([]scoring.UserChatStanding, error) {
	return s.standings, nil
}

func TestMiniappActive_ShowsWhatIsStillRunningWithItsBroadcast(t *testing.T) {
	now := time.Now()
	soon := now.Add(2 * time.Hour)
	started := now.Add(-30 * time.Minute)
	message, topic := int64(42), int64(17)
	active := &stubActive{active: []scoring.ActivePrediction{
		{
			ChatID: common.ChatID{Value: -1001234567890}, PollMessageID: &message, PollTopicID: &topic,
			ChatTitle: "Прогнозы", Game: competition.GameCS2, EventName: "IEM",
			PointsMode: competition.PointsSeries, Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 3},
			ScheduledAt: &soon, ClosesAt: soon, VotingOpen: true, FirstTeamName: "G2", SecondTeamName: "NAVI",
			PredictedScore: competition.MatchScore{First: 2, Second: 0},
			StreamURL:      "https://twitch.tv/esl_csgo",
		},
		{
			ChatID: common.ChatID{Value: -1001234567890}, Live: true, ChatTitle: "Прогнозы", Game: competition.GameDota2, EventName: "TI",
			ScheduledAt: &started, ClosesAt: started, FirstTeamName: "Spirit", SecondTeamName: "Tundra",
			PredictedScore: competition.MatchScore{First: 2, Second: 1},
		},
	}}
	handler := activeHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), active, &testScheduleMembership{allowed: true})

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/active",
		signInitData(t, `{"id":7,"first_name":"Root"}`, now)))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	var body activeDTO
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Count != 2 {
		t.Fatalf("count = %d, want both", body.Count)
	}
	if rule := body.Entries[0].Scoring; rule == nil || rule.Mode != competition.PointsSeries || rule.Series != "BO3" || len(rule.Awards) != 3 || rule.Awards[0] != 3 || body.Entries[1].Scoring != nil {
		t.Fatal("missing or invented poll rules")
	}
	if body.Entries[0].Stream != "https://twitch.tv/esl_csgo" {
		t.Fatalf("expected the broadcast on the upcoming match, got %+v", body.Entries[0])
	}
	if body.Entries[0].PollURL != "https://t.me/c/1234567890/17/42" || body.Entries[1].PollURL != "" {
		t.Fatalf("poll URLs: %+v", body.Entries)
	}
	if body.Entries[0].Live {
		t.Fatal("a match two hours away is not under way")
	}
	// A match already started: the poll is closed and there is nothing to
	// do but watch, which the screen says rather than implying it is still
	// open.
	if !body.Entries[1].Live {
		t.Fatalf("expected the started match to be marked live, got %+v", body.Entries[1])
	}
	if body.Entries[1].Stream != "" {
		t.Fatal("no broadcast published means no link, not an empty one")
	}
}

type liveForecastReader struct {
	stubActive
	requested int
	forecasts map[common.PollID]*common.AIForecast
}

func (s *liveForecastReader) AIForecasts(_ context.Context, ids []common.PollID) (map[common.PollID]*common.AIForecast, error) {
	s.requested += len(ids)
	return s.forecasts, nil
}

func TestActiveReauthorizesBeforeReadingForecasts(t *testing.T) {
	now := time.Now()
	id := common.ChatID{Value: -1001234567890}
	msg := int64(42)
	rows := &liveForecastReader{stubActive: stubActive{active: []scoring.ActivePrediction{
		{ChatID: id, PollMessageID: &msg, ChatTitle: "Group", PollClosed: true},
		{ChatID: id, PollMessageID: &msg, ChatTitle: "Group", PollClosed: true},
	}}}
	authz := &testScheduleMembership{allowed: true}
	handler := activeHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), rows, authz)
	for i, allowed := range []bool{true, false, true} {
		authz.allowed = allowed
		got := httptest.NewRecorder()
		before := rows.requested
		handler.ServeHTTP(got, miniAppRequest(t, "/api/miniapp/v1/me/active", signInitData(t, `{"id":7,"first_name":"Root"}`, now)))
		var body activeDTO
		want := 0
		if allowed {
			want = 2
		}
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &body) != nil || body.Count != want || len(body.Entries) != want || rows.requested-before != want || authz.calls != i+1 || got.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("incorrect read after membership change")
		}
	}
	personal := []scoring.ActivePrediction{{ChatID: common.ChatID{Value: 8}}, {ChatID: id}, {ChatID: common.ChatID{Value: 7}}}
	got, _, err := activeView(t.Context(), &stubActive{active: personal}, common.UserID{Value: 7}, scope{}, nil, common.SystemUTCClock())
	if err != nil || len(got) != 1 || got[0].ChatID.Value != 7 {
		t.Fatal("unverified group or foreign private scope")
	}
}

func TestActiveForecastsOnlyForConfirmedClosedPolls(t *testing.T) {
	user := common.ChatID{Value: 7}
	rows := &liveForecastReader{forecasts: map[common.PollID]*common.AIForecast{}}
	for _, state := range []struct{ voting, closed bool }{{true, false}, {false, false}, {false, true}} {
		id := common.NewPollID()
		rows.active = append(rows.active, scoring.ActivePrediction{PollID: id, ChatID: user, VotingOpen: state.voting, PollClosed: state.closed, Consensus: &scoring.PollConsensus{Total: 3}})
		// Simulate a later read returning more than the requested snapshot.
		rows.forecasts[id] = &common.AIForecast{Score: "2:1", Reason: "private"}
	}
	handler := activeHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), rows, nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/active", signInitData(t, `{"id":7,"first_name":"Root"}`, time.Now())))
	var body activeDTO
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &body) != nil || len(body.Entries) != 3 {
		t.Fatal("missing active entries")
	}
	if rows.requested != 1 || !body.Entries[2].PollClosed || body.Entries[2].AI == nil || body.Entries[2].Consensus == nil {
		t.Fatal("only a confirmed closed poll should load its forecast")
	}
	for _, e := range body.Entries[:2] {
		if e.PollClosed || e.AI != nil || e.Consensus != nil {
			t.Fatal("unconfirmed voting result exposed")
		}
	}
}

func TestMiniappChats_ReportsMedalsWhereTheyWereWon(t *testing.T) {
	now := time.Now()
	first, second := common.ChatID{Value: -1}, common.ChatID{Value: -2}
	active := &stubActive{
		standings: []scoring.UserChatStanding{
			{ChatID: first, ChatTitle: "Друзья", Points: 40, CorrectPredictions: 8, Predictions: 10, Tournaments: 2},
			{ChatID: second, ChatTitle: "Работа", Points: 5, CorrectPredictions: 1, Predictions: 4, Tournaments: 1},
		},
		medals: []scoring.EventMedal{
			{ChatID: first, ChatTitle: "Друзья", EventName: "Major", Game: competition.GameCS2, Place: 1},
			{ChatID: first, ChatTitle: "Друзья", EventName: "Minor", Game: competition.GameCS2, Place: 1},
			{ChatID: first, ChatTitle: "Друзья", EventName: "Cup", Game: competition.GameCS2, Place: 3},
		},
	}
	handler := chatsHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), active)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/chats",
		signInitData(t, `{"id":7,"first_name":"Root"}`, now)))

	var body chatsDTO
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Count != 2 {
		t.Fatalf("count = %d, want both chats", body.Count)
	}
	if body.Chats[0].Gold != 2 || body.Chats[0].Bronze != 1 || body.Chats[0].Accuracy != 80 {
		t.Fatalf("chat = %+v, want its own medals and accuracy", body.Chats[0])
	}
	// A chat where nothing was won still appears: the record is the point,
	// and an empty cabinet is an honest answer.
	if body.Chats[1].Gold != 0 || body.Chats[1].Predictions != 4 {
		t.Fatalf("chat = %+v, want it listed without medals", body.Chats[1])
	}
}

// Both are personal, so both sit behind the same two gates.
func TestMiniappActiveAndChats_RequireASignedLaunchAndAccess(t *testing.T) {
	deps := miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{})
	for name, handler := range map[string]http.Handler{
		"active": activeHandler(deps, &stubActive{}, nil),
		"chats":  chatsHandler(deps, &stubActive{}),
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/miniapp/v1/me/"+name, nil))
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", name, recorder.Code)
		}
		recorder = httptest.NewRecorder()
		handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/"+name,
			signInitData(t, `{"id":42,"first_name":"A"}`, time.Now())))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403", name, recorder.Code)
		}
	}
}

type changingMembership struct {
	testScheduleMembership
	onCheck func()
}

func (m *changingMembership) IsMember(context.Context, common.ChatID, common.UserID) (bool, error) {
	m.calls++
	m.onCheck()
	return m.allowed, nil
}

func TestActiveRechecksVoteDuringMembershipLookup(t *testing.T) {
	now := time.Now().UTC()
	user := common.UserID{Value: 7}
	group := common.ChatID{Value: -1000000000883}
	deadline := now.Add(time.Hour)
	msg := int64(42)
	old := scoring.ActivePrediction{ChatID: group, PollID: common.NewPollID(), VotingOpen: true, ScheduledAt: &deadline, ClosesAt: deadline, PollMessageID: &msg}
	reader := &stubActive{active: []scoring.ActivePrediction{old}}
	auth := &changingMembership{testScheduleMembership: testScheduleMembership{allowed: true}, onCheck: func() { reader.active = nil }}
	rows, _, err := activeView(t.Context(), reader, user, scope{}, auth, common.FixedClock(now))
	if err != nil || auth.calls != 1 || len(rows) != 0 {
		t.Fatal("withdrawn vote returned after membership check")
	}
	reader.active = []scoring.ActivePrediction{old}
	auth.onCheck = func() {
		moved := old
		moved.ScheduledAt, moved.PollMessageID, moved.VotingOpen = nil, nil, false
		reader.active = []scoring.ActivePrediction{moved}
	}
	rows, _, err = activeView(t.Context(), reader, user, scope{}, auth, common.FixedClock(now))
	if err != nil || auth.calls != 2 || len(rows) != 1 || rows[0].ScheduledAt != nil || rows[0].PollMessageID != nil || rows[0].VotingOpen {
		t.Fatal("obsolete poll actions returned after schedule change")
	}
}

func TestActiveOmitsObsoleteDeadlineWhileRescheduling(t *testing.T) {
	now := time.Now()
	previous := now.Add(time.Hour).Truncate(time.Second)
	moved := previous.Add(time.Hour)
	user := common.ChatID{Value: 7}
	entries := &stubActive{active: []scoring.ActivePrediction{{ChatID: user, ScheduledAt: nil, ClosesAt: previous}, {ChatID: user, ScheduledAt: &moved, ClosesAt: previous}}}
	handler := activeHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), entries, nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, miniAppRequest(t, "/api/miniapp/v1/me/active", signInitData(t, `{"id":7,"first_name":"Root"}`, now)))
	var body struct {
		Entries []map[string]any `json:"entries"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Entries) != 2 {
		t.Fatal("active list failed")
	}
	for _, row := range body.Entries {
		if row["closes_at"] != nil || row["voting_open"] != false || row["poll_url"] != nil {
			t.Fatal("obsolete deadline or vote action on a rescheduled match")
		}
	}
}

func TestActiveEntryRequiresCurrentDeadlineOrConfirmedClosure(t *testing.T) {
	now := time.Now().UTC()
	start := now.Add(time.Hour)
	msg := int64(42)
	row := scoring.ActivePrediction{
		ChatID: common.ChatID{Value: -1000000000883}, PollMessageID: &msg,
		ScheduledAt: &start, ClosesAt: start, VotingOpen: true,
		PollPrices: scoring.PollPrices{ModelPrices: "estimate"}, Consensus: &scoring.PollConsensus{},
	}
	ai := &common.AIForecast{}
	if e := activeEntry(row, now, nil, ai); !e.VotingOpen || e.PollURL == "" || e.ModelPrices == "" || e.Consensus != nil || e.AI != nil {
		t.Fatal("open poll lost its action or revealed the result")
	}
	if e := activeEntry(row, start, nil, ai); e.VotingOpen || e.PollClosed || e.PollURL != "" || e.Consensus != nil || e.AI != nil {
		t.Fatal("deadline alone must not confirm closure")
	}
	row.Live = true
	if e := activeEntry(row, now, nil, ai); e.VotingOpen || e.PollURL != "" {
		t.Fatal("live match offered a vote")
	}
	row.Live, row.ScheduledAt = false, nil
	if e := activeEntry(row, now, nil, ai); e.VotingOpen || e.PollURL != "" || e.ModelPrices != "" || !e.ClosesAt.IsZero() {
		t.Fatal("obsolete poll details survived a missing start time")
	}
	row.PollClosed = true
	if e := activeEntry(row, now, nil, ai); e.VotingOpen || e.PollClosed || e.PollURL != "" || e.Consensus != nil || e.AI != nil {
		t.Fatal("contradictory status must fail closed")
	}
	row.VotingOpen = false
	if e := activeEntry(row, now, nil, ai); e.VotingOpen || !e.PollClosed || e.PollURL == "" || e.AI == nil || e.Consensus == nil || e.ModelPrices != "" {
		t.Fatal("confirmed result lost its read-only view")
	}
}

type filteredPlayerStats struct {
	*stubActive
	period scoring.StatsPeriod
	user   common.UserID
}

func (s *filteredPlayerStats) UserChatStatsForPeriod(_ context.Context, user common.UserID, period scoring.StatsPeriod) ([]scoring.UserChatStanding, error) {
	s.user, s.period = user, period
	return []scoring.UserChatStanding{{ChatID: common.ChatID{Value: -10}, Points: 3, Predictions: 2, CorrectPredictions: 1, Tournaments: 1}}, nil
}

func TestChatStatisticsAndMedalsShareFilters(t *testing.T) {
	id := common.ChatID{Value: -10}
	active := &filteredPlayerStats{stubActive: &stubActive{
		standings: []scoring.UserChatStanding{{ChatID: id, Points: 8, Predictions: 3, CorrectPredictions: 2, Tournaments: 2}},
		medals: []scoring.EventMedal{
			{ChatID: id, Game: competition.GameCS2, Place: 1}, {ChatID: id, Game: competition.GameDota2, Place: 2},
			{ChatID: common.ChatID{Value: -11}, Game: competition.GameCS2, Place: 3},
		},
	}}
	handler := chatsHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), active)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, miniAppRequest(t, "/api/miniapp/v1/me/chats?game=cs2&chat=-10&user_id=8", signInitData(t, `{"id":7}`, time.Now())))
	var body chatsDTO
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Count != 1 || len(body.Chats) != 1 || len(body.Medals) != 1 {
		t.Fatal("wrong number of chats or medals for filters")
	}
	c := body.Chats[0]
	if c.Points != 3 || c.Accuracy != 50 || c.Predictions != 2 || c.Tournaments != 1 || c.Gold != 1 || c.Silver != 0 || c.Bronze != 0 {
		t.Fatal("chat results and medals use different filters")
	}
	if active.user.Value != 7 || active.period.Kind != scoring.PeriodAllTime || active.period.Game != competition.GameCS2 ||
		active.period.ChatID == nil || *active.period.ChatID != id {
		t.Fatal("missing actor, chat or game in grouped query")
	}
}

func TestClosedActiveForecastRequiresConsistentStatus(t *testing.T) {
	row := scoring.ActivePrediction{PollClosed: true}
	for _, status := range []string{"SAVED", "STALE", "DISABLED", "RETRY", "PAUSED", "UNAVAILABLE"} {
		entry := activeEntry(row, time.Now(), &common.AIState{Status: status}, &common.AIForecast{Score: "2:1"})
		if (entry.AI != nil) != (status == "SAVED") {
			t.Fatal("forecast inconsistent with", status)
		}
	}
}
