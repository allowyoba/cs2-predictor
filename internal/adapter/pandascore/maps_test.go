package pandascore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestMapScoresUseTeamIDsAndSkipIncompleteGames(t *testing.T) {
	games := []mapGameDTO{
		{Position: 2, Status: "finished", Complete: true, Map: namedDTO{Name: "Nuke"}, Scores: []resultDTO{{TeamID: 2, Score: new(10)}, {TeamID: 1, Score: new(13)}}},
		{Position: 1, Status: "finished", Complete: true, Map: namedDTO{Name: "Dust2"}, Scores: []resultDTO{{TeamID: 1, Score: new(13)}, {TeamID: 2, Score: new(7)}}},
		{Position: 3, Status: "finished", Complete: false, Scores: []resultDTO{{TeamID: 1, Score: new(13)}, {TeamID: 2, Score: new(0)}}},
	}
	got := mapGameScores(games, 1, 2)
	if len(got) != 2 || got[0].Name != "Dust2" || got[1].First != 13 || got[1].Second != 10 {
		t.Fatalf("maps: %+v", got)
	}
}

func TestMapScoresCacheTracksTeamOrder(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/csgo/matches/123/games" {
			t.Errorf("unexpected map request: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`[{"position":1,"status":"finished","complete":true,"rounds_score":[{"team_id":1,"score":13},{"team_id":2,"score":7}]}]`))
	}))
	defer server.Close()
	provider := NewProvider(Config{BaseURL: server.URL, Token: "test-token", PageSize: 50, MapScoresEnabled: true}, server.Client())
	match := competition.Match{ID: common.NewMatchID(), ExternalID: "123", Status: competition.MatchFinished,
		Score: &competition.MatchScore{First: 1}, FirstTeam: &competition.Team{ID: common.NewTeamID(), ExternalID: "1"},
		SecondTeam: &competition.Team{ID: common.NewTeamID(), ExternalID: "2"}}
	for range 2 {
		first := provider.mapScores(context.Background(), match)
		if len(first) != 1 || first[0].First != 13 || first[0].Second != 7 {
			t.Fatalf("initial maps: %+v", first)
		}
	}
	match.FirstTeam, match.SecondTeam = match.SecondTeam, match.FirstTeam
	match.Score = &competition.MatchScore{Second: 1}
	swapped := provider.mapScores(context.Background(), match)
	if len(swapped) != 1 || swapped[0].First != 7 || swapped[0].Second != 13 || calls.Load() != 2 {
		t.Fatalf("swapped maps: %+v after %d requests", swapped, calls.Load())
	}
}

func TestOnlyCompleteMapSnapshotsCanReplaceResults(t *testing.T) {
	score := &competition.MatchScore{First: 2, Second: 1}
	good := []competition.MapScore{{Position: 1, First: 13, Second: 8}, {Position: 2, First: 9, Second: 13}, {Position: 3, First: 16, Second: 14}}
	if !completeMaps(good, score) {
		t.Fatal("valid snapshot rejected")
	}
	for _, bad := range [][]competition.MapScore{nil, good[:2], {good[0], good[0], good[2]}, {good[0], good[1], {Position: 3, First: 10, Second: 13}}, {good[0], good[1], {Position: 3, First: 13, Second: -1}}} {
		if completeMaps(bad, score) {
			t.Fatal("invalid snapshot accepted")
		}
	}
}
