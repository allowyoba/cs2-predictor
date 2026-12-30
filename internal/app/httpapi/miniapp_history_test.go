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

// The history screen is a cross-chat feed, so every row has to carry what
// distinguishes it: the discipline and the tournament. Without those, two
// rows of team names read as duplicates.

type stubHistory struct {
	bets     []scoring.UserBet
	askedFor common.UserID
}

func (s *stubHistory) UserBets(_ context.Context, userID common.UserID, _ *common.ChatID, _ int) ([]scoring.UserBet, error) {
	s.askedFor = userID
	return s.bets, nil
}

func historyBet(game competition.GameCode, event string, correct bool, at time.Time) scoring.UserBet {
	predicted := competition.MatchScore{First: 2, Second: 0}
	actual := competition.MatchScore{First: 2, Second: 1}
	if !correct {
		actual = competition.MatchScore{First: 0, Second: 2}
	}
	return scoring.UserBet{
		PlayedAt: at, ChatTitle: "Прогнозы", FirstTeamName: "G2", SecondTeamName: "NAVI",
		PredictedScore: predicted, ActualScore: actual, Correct: correct, Points: 1,
		Game: game, EventName: event,
	}
}

func TestMiniappHistory_ServesTheSignedUsersOwnFeedWithContext(t *testing.T) {
	now := time.Now()
	history := &stubHistory{bets: []scoring.UserBet{
		historyBet(competition.GameCS2, "IEM Katowice", true, now),
		historyBet(competition.GameDota2, "The International", false, now.Add(-time.Hour)),
	}}
	handler := historyHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), history, nil)
	initData := signInitData(t, `{"id":7,"first_name":"Root"}`, now)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/history", initData))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body)
	}
	if history.askedFor.Value != 7 {
		t.Fatalf("read history for %d, want the signed user", history.askedFor.Value)
	}
	var body historyDTO
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Count != 2 {
		t.Fatalf("count = %d, want both entries", body.Count)
	}
	first := body.Entries[0]
	if first.Game != "CS2" || first.Event != "IEM Katowice" || first.Chat != "Прогнозы" {
		t.Fatalf("entry = %+v, want the discipline and tournament on the row", first)
	}
	if first.Predicted != "2:0" || first.Actual != "2:1" {
		t.Fatalf("entry = %+v, want both scorelines", first)
	}
}

func TestMiniappHistory_FiltersByGameAndResult(t *testing.T) {
	now := time.Now()
	history := &stubHistory{bets: []scoring.UserBet{
		historyBet(competition.GameCS2, "IEM", true, now),
		historyBet(competition.GameCS2, "IEM", false, now),
		historyBet(competition.GameDota2, "TI", true, now),
	}}
	handler := historyHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), history, nil)
	initData := signInitData(t, `{"id":7,"first_name":"Root"}`, now)

	decode := func(query string) historyDTO {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/history"+query, initData))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", query, recorder.Code)
		}
		var body historyDTO
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	if got := decode("?game=cs2").Count; got != 2 {
		t.Fatalf("CS2 entries = %d, want 2", got)
	}
	if got := decode("?result=wrong").Count; got != 1 {
		t.Fatalf("wrong entries = %d, want 1", got)
	}
	if got := decode("?game=DOTA2&result=correct").Count; got != 1 {
		t.Fatalf("filters must compose, got %d", got)
	}

	// A filter the API doesn't know is refused rather than silently
	// ignored: a screen showing everything while a chip says otherwise is
	// worse than an error.
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/history?result=maybe", initData))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
}

// The feed is personal, so the same two gates apply as everywhere else.
func TestMiniappHistory_RequiresASignedLaunchAndAccess(t *testing.T) {
	history := &stubHistory{}
	handler := historyHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}), history, nil)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/miniapp/v1/me/history", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/history",
		signInitData(t, `{"id":42,"first_name":"A"}`, time.Now())))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
	if history.askedFor.Value != 0 {
		t.Fatal("no history is read for somebody who may not see it")
	}
}

// Somebody in two groups following the same tournament predicts the same
// match twice. Two identical rows in a feed read as a bug, so they collapse
// into one that says how many chats it was.
func TestMiniappHistory_MergesTheSamePredictionMadeInSeveralChats(t *testing.T) {
	now := time.Now()
	same := historyBet(competition.GameCS2, "IEM Katowice", true, now)
	same.MatchID = common.NewMatchID()
	same.PointsMode = competition.PointsCurrent
	same.Format = competition.SeriesFormat{Kind: competition.BestOf, Size: 3}
	inAnotherChat := same
	inAnotherChat.PointsMode = competition.PointsSeries
	inAnotherChat.ChatTitle = "Второй чат"
	other := same
	other.MatchID = common.NewMatchID()

	history := &stubHistory{bets: []scoring.UserBet{same, other, inAnotherChat}}
	limited := buildHistory(history.bets, historyFilter{limit: 1})
	if limited.Count != 1 || limited.Entries[0].Chats != 2 || limited.Entries[0].Points != 2*same.Points {
		t.Fatalf("entry at the response limit lost a matching chat: %+v", limited)
	}
	handler := historyHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), history, nil)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, miniAppRequest(t, "/api/miniapp/v1/me/history",
		signInitData(t, `{"id":7,"first_name":"Root"}`, now)))

	var body historyDTO
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Count != 2 {
		t.Fatalf("count = %d, want the duplicate merged away", body.Count)
	}
	if body.Entries[0].Chats != 2 {
		t.Fatalf("chats = %d, want the merged row to say it was two", body.Entries[0].Chats)
	}
	if body.Entries[0].Scoring != nil || !body.Entries[0].MixedScoring || body.Entries[1].Scoring == nil || body.Entries[1].Scoring.Mode != competition.PointsCurrent {
		t.Fatal("history presented a single rule for different scales")
	}
	// The points from both chats belong to the person either way.
	if body.Entries[0].Points != same.Points+inAnotherChat.Points {
		t.Fatalf("points = %d, want them summed", body.Entries[0].Points)
	}
	if body.Entries[1].Chats != 1 {
		t.Fatalf("a single prediction stays a single one, got %d", body.Entries[1].Chats)
	}
}

type pagedHistoryStub struct {
	stubHistory
	after *scoring.UserBetCursor
}

func (s *pagedHistoryStub) UserBetsPage(_ context.Context, _ common.UserID, _ *common.ChatID, _ competition.GameCode, _ string, _ int, after *scoring.UserBetCursor) ([]scoring.UserBet, *scoring.UserBetCursor, error) {
	s.after = after
	if after != nil {
		return nil, nil, nil
	}
	bet := s.bets[0]
	return s.bets, &scoring.UserBetCursor{PlayedAt: bet.PlayedAt, MatchID: bet.MatchID, PredictedScore: bet.PredictedScore}, nil
}

func TestMiniappHistoryRoundTripsPageCursor(t *testing.T) {
	now := time.Now().UTC()
	bet := historyBet(competition.GameCS2, "Cup", true, now)
	bet.MatchID = common.NewMatchID()
	history := &pagedHistoryStub{stubHistory: stubHistory{bets: []scoring.UserBet{bet}}}
	handler := historyHandler(miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{}, 7), history, nil)
	initData := signInitData(t, `{"id":7,"first_name":"Root"}`, now)

	get := func(query string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, miniAppRequest(t, "/api/miniapp/v1/me/history"+query, initData))
		return w
	}
	first := get("")
	var body historyDTO
	if err := json.Unmarshal(first.Body.Bytes(), &body); err != nil || first.Code != http.StatusOK || body.NextCursor == "" {
		t.Fatalf("want first page with cursor, got %d: %s (%v)", first.Code, first.Body, err)
	}
	second := get("?cursor=" + body.NextCursor)
	if second.Code != http.StatusOK || history.after == nil || history.after.MatchID != bet.MatchID ||
		!history.after.PlayedAt.Equal(bet.PlayedAt) || history.after.PredictedScore != bet.PredictedScore {
		t.Fatalf("cursor did not round-trip: %+v (%d)", history.after, second.Code)
	}
	if invalid := get("?cursor=malformed"); invalid.Code != http.StatusBadRequest {
		t.Fatalf("malformed cursor status=%d, want 400", invalid.Code)
	}
}

type groupedHistory struct {
	stubHistory
	queries int
}

func (s *groupedHistory) ClosedConsensus(_ context.Context, user common.UserID, id common.ChatID, matches []common.MatchID) (map[common.MatchID]*scoring.PollConsensus, error) {
	s.queries++
	out := map[common.MatchID]*scoring.PollConsensus{}
	if id.Value == -10 && user.Value == 7 {
		for _, m := range matches {
			out[m] = &scoring.PollConsensus{Total: 3, SameScore: 2, Majority: competition.OutcomeFirst, Agreed: true, Votes: 2}
		}
	}
	return out, nil
}

func TestHistoryConsensusRequiresOneCurrentGroup(t *testing.T) {
	history := &groupedHistory{}
	member := &testScheduleMembership{}
	id, user := common.ChatID{Value: -10}, common.UserID{Value: 7}
	rows := []historyEntryDTO{{matchID: common.NewMatchID(), Chats: 1}, {matchID: common.NewMatchID(), Chats: 2}}
	addHistoryConsensus(t.Context(), history, member, user, nil, rows)
	addHistoryConsensus(t.Context(), history, member, user, &id, rows)
	if history.queries != 0 || member.calls != 1 || rows[0].Consensus != nil {
		t.Fatal("read after leaving")
	}
	member.allowed = true
	addHistoryConsensus(t.Context(), history, member, user, &id, rows)
	if history.queries != 1 || rows[0].Consensus == nil || rows[1].Consensus != nil {
		t.Fatal("wrong group aggregation")
	}
	raw, _ := json.Marshal(rows)
	var decoded []map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded[0]["matchID"] != nil || decoded[0]["consensus"] == nil {
		t.Fatal("identity leak or comparison missing")
	}
}

func TestHistoryKeepsOddsScopedToOneChat(t *testing.T) {
	bets := []scoring.UserBet{{MatchID: common.NewMatchID(), ChatID: common.ChatID{Value: 1}, Odds: &scoring.BetOdds{ProfitMilli: -1000}}}
	filter := historyFilter{limit: 2}
	if entries := buildHistory(bets, filter).Entries; len(entries) != 1 || entries[0].Odds == nil || entries[0].Odds.ProfitMilli != -1000 {
		t.Fatal("missing loss")
	}
	bets = append(bets, scoring.UserBet{MatchID: bets[0].MatchID, ChatID: common.ChatID{Value: 2}, SettlementPending: true})
	if entries := buildHistory(bets, filter).Entries; len(entries) != 1 || entries[0].Odds != nil || !entries[0].SettlementPending {
		t.Fatal("mixed settlement")
	}
}
