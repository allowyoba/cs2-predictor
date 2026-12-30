package httpapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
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

type cardTestCatalog struct {
	competition.Catalog
	match competition.Match
}

func (c *cardTestCatalog) FindMatch(context.Context, common.MatchID) (*competition.Match, error) {
	return &c.match, nil
}

func (*cardTestCatalog) FindEvent(context.Context, common.EventID) (*competition.Event, error) {
	return &competition.Event{Name: "Cup", Game: competition.GameCS2}, nil
}

func TestMatchCardRevalidatesOnSameURL(t *testing.T) {
	at := time.Date(2026, 8, 12, 14, 30, 0, 0, time.UTC)
	c := &cardTestCatalog{match: competition.Match{
		FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"},
		Status: competition.MatchNotStarted, ScheduledAt: &at, Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 3},
	}}
	h := matchCardHandler(c)
	id := common.NewMatchID().Value.String()
	var etag string
	get := func(status int) {
		t.Helper()
		req := httptest.NewRequest("GET", "/card?tz=UTC", nil)
		req.SetPathValue("id", id)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Cache-Control") != "public, no-cache" {
			t.Fatalf("status %d cache %q", w.Code, w.Header().Get("Cache-Control"))
		}
		tag := w.Header().Get("ETag")
		if tag == "" || (status == 200 && (tag == etag || w.Body.Len() == 0)) || (status == 304 && (tag != etag || w.Body.Len() != 0)) {
			t.Fatalf("invalid conditional response, status %d", status)
		}
		etag = tag
	}
	get(200)
	get(304)
	at = at.Add(time.Hour)
	get(200)
	c.match.Status = competition.MatchPostponed
	get(200)
	c.match.Status = competition.MatchForfeit
	get(200)
	c.match.Score = &competition.MatchScore{First: 2}
	get(200)
	c.match.Status = competition.MatchFinished
	get(200)
	c.match.Score.Second = 1
	get(200)
	c.match.FirstTeam, c.match.SecondTeam = c.match.SecondTeam, c.match.FirstTeam
	get(200)
	c.match.Format.Size = 5
	get(200)
	get(304)
}
