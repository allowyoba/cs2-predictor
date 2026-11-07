package httpapi

import (
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/matchcard"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPublicMatchCardUsesFinalStatusAndChatTimezone(t *testing.T) {
	instant := time.Date(2026, 11, 6, 16, 0, 0, 0, time.UTC)
	match := &competition.Match{FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"}, ScheduledAt: &instant, Status: competition.MatchRunning, Score: &competition.MatchScore{First: 1, Second: 0}}
	event := &competition.Event{Name: "Event", Game: competition.GameCS2}
	req := httptest.NewRequest("GET", "/card?tz=Europe%2FMoscow&lang=en", nil)
	live := publicMatchScene(req, match, event, matchcard.Logo{}, matchcard.Logo{})
	if live.Kind != "match" || live.Winner != 0 || !strings.Contains(live.Footer, "19:00") || !strings.Contains(live.Detail, "UTC+03:00") {
		t.Fatalf("live score presented as result or wrong timezone: %+v", live)
	}
	match.Status = competition.MatchFinished
	final := publicMatchScene(req, match, event, matchcard.Logo{}, matchcard.Logo{})
	if final.Kind != "result" || final.Winner != 1 || final.Footer != "" || final.Detail != "" {
		t.Fatalf("final result %+v", final)
	}
	match.Score.Second = 1
	if tied := publicMatchScene(req, match, event, matchcard.Logo{}, matchcard.Logo{}); tied.Winner != 0 {
		t.Fatal("draw has a highlighted winner")
	}
}
