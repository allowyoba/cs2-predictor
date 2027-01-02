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

func TestMapScoresTrackTeamOrder(t *testing.T) {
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
	match := competition.Match{Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 1}, ID: common.NewMatchID(), ExternalID: "123", Status: competition.MatchFinished,
		Score: &competition.MatchScore{First: 1}, FirstTeam: &competition.Team{ID: common.NewTeamID(), ExternalID: "1"},
		SecondTeam: &competition.Team{ID: common.NewTeamID(), ExternalID: "2"}}
	first, err := provider.MapScores(context.Background(), match)
	if err != nil || len(first) != 1 || first[0].First != 13 || first[0].Second != 7 {
		t.Fatalf("initial maps: %+v", first)
	}
	match.FirstTeam, match.SecondTeam = match.SecondTeam, match.FirstTeam
	match.Score = &competition.MatchScore{Second: 1}
	swapped, err := provider.MapScores(context.Background(), match)
	if err != nil || len(swapped) != 1 || swapped[0].First != 7 || swapped[0].Second != 13 || calls.Load() != 2 {
		t.Fatalf("swapped maps: %+v after %d requests", swapped, calls.Load())
	}
}

func TestOnlyCompleteMapSnapshotsCanReplaceResults(t *testing.T) {
	format := competition.SeriesFormat{Kind: competition.BestOf, Size: 3}
	score := &competition.MatchScore{First: 2, Second: 1}
	good := []competition.MapScore{{Position: 1, First: 13, Second: 8}, {Position: 2, First: 9, Second: 13}, {Position: 3, First: 16, Second: 14}}
	if !format.CompleteMaps(good, score) {
		t.Fatal("valid snapshot rejected")
	}
	for _, bad := range [][]competition.MapScore{nil, good[:2], {good[0], {Position: 2, First: 13, Second: 8}, {Position: 3, First: 9, Second: 13}}, {good[0], good[0], good[2]}, {good[0], good[1], {Position: 3, First: 10, Second: 13}}, {good[0], good[1], {Position: 3, First: 13, Second: -1}}} {
		if format.CompleteMaps(bad, score) {
			t.Fatal("invalid snapshot accepted")
		}
	}
}

func TestMapSeriesOrder(t *testing.T) {
	for _, tc := range []struct {
		format competition.SeriesFormat
		order  string
		valid  bool
	}{
		{competition.SeriesFormat{Kind: competition.BestOf, Size: 1}, "B", true},
		{competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2}, "BA", true},
		{competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2}, "BB", true},
		{competition.SeriesFormat{Kind: competition.BestOf, Size: 3}, "BBA", false},
		{competition.SeriesFormat{Kind: competition.BestOf, Size: 3}, "BAB", true},
		{competition.SeriesFormat{Kind: competition.BestOf, Size: 5}, "AAABB", false},
		{competition.SeriesFormat{Kind: competition.BestOf, Size: 5}, "ABABA", true},
		{competition.SeriesFormat{Kind: competition.FirstTo, Size: 3}, "BBBA", false},
	} {
		var score competition.MatchScore
		var maps []competition.MapScore
		for i, winner := range tc.order {
			m := competition.MapScore{Position: i + 1}
			if winner == 'A' {
				m.First = 13
				score.First++
			} else {
				m.Second = 13
				score.Second++
			}
			maps = append(maps, m)
		}
		if tc.format.CompleteMaps(maps, &score) != tc.valid {
			t.Errorf("%v: %s", tc.format, tc.order)
		}
	}
}

func TestOptionalMapsNeverDelaySeries(t *testing.T) {
	for _, game := range []competition.GameCode{competition.GameCS2, competition.GameDota2} {
		t.Run(string(game), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) > 1 {
					t.Error("unexpected optional request")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				_, _ = w.Write([]byte(`[{"id":7,"status":"finished","serie":{"id":1},"number_of_games":3,"opponents":[{"opponent":{"id":1}},{"opponent":{"id":2}}],"results":[{"team_id":1,"score":2},{"team_id":2,"score":0}]}]`))
			}))
			defer server.Close()
			provider := NewProvider(Config{BaseURL: server.URL, Token: "fixture", MapScoresEnabled: true, PageSize: 50, EventBatchSize: 1}, server.Client())
			matches, err := provider.Matches(t.Context(), []competition.Event{{Game: game, ExternalID: "1"}})
			if err != nil || len(matches) != 1 || matches[0].Score == nil || matches[0].Score.First != 2 || calls.Load() != 1 {
				t.Fatal("series unavailable", err)
			}
		})
	}
}
